// Package jobs implements the scoped, durable basic-jobs API.
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

const (
	maxTitle = 240
	maxBrief = 32 * 1024
)

var validStatuses = map[string]bool{
	"active": true, "parked": true, "blocked": true, "completed": true,
}

type registration struct {
	publicProjection func(context.Context, *sql.Tx, string, string) error
	blockerCondition func(context.Context, *sql.Tx, core.Scope, string, bool) error
	pusher           *QuestionPusher
}

type Option func(*registration)

// WithPublicProjection supplies the optional publication owner's transactional
// refresh. Only assignment/status changes can affect approved job cards.
func WithPublicProjection(refresh func(context.Context, *sql.Tx, string, string) error) Option {
	return func(r *registration) { r.publicProjection = refresh }
}

// WithBlockerCondition supplies the owned-condition handler for job blockers.
func WithBlockerCondition(update func(context.Context, *sql.Tx, core.Scope, string, bool) error) Option {
	return func(r *registration) { r.blockerCondition = update }
}

// Register mounts the basic jobs API on the shared project API mux.
func Register(mux apiroutes.Registrar, store *core.Store, options ...Option) {
	var config registration
	for _, option := range options {
		option(&config)
	}
	registerWorkerSpawn(mux, store, config)
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/notes", createNote(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/notes", listNotes(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/notes/{note_id}", getNote(store))
	apiroutes.Client(mux).HandleFunc("PATCH /api/v1/projects/{project_id}/notes/{note_id}", patchNote(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/notes/{note_id}/history", noteHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/notes/{note_id}/history/{revision}", getNoteRevision(store))
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/jobs", createJob(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs", listJobs(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/delivery", delivery(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}", getJob(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/status", getJobStatus(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/changes", listChanges(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/summary", snapshotRead(store, getSummary))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/jobs/{job_id}/summary", replaceSummary(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/summary/history", summaryHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/summary/history/{revision}", getSummaryRevision(store))
	apiroutes.Client(mux).HandleFunc("PATCH /api/v1/projects/{project_id}/jobs/{job_id}", editJob(store, config))
	apiroutes.Private(mux).HandleFunc("PUT /api/v1/projects/{project_id}/jobs/{job_id}/visitors", editJobVisitors(store, config))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/history", jobHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/history/{revision}", getJobRevision(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/progress/history", currentProgressHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/log", getJobLog(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/updates", updateHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/checklist", getChecklist(store))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/jobs/{job_id}/checklist", replaceChecklist(store))
	apiroutes.Client(mux).HandleFunc("PATCH /api/v1/projects/{project_id}/jobs/{job_id}/checklist/items/{item_id}", updateChecklistItem(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/checklist/history", checklistHistory(store))
	registerQuestions(mux, store, config)
	registerFiles(mux, store)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/checkpoints/latest", latestCheckpoint(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/checkpoints", checkpointHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/primary-job", workerRead(store, readPrimaryJob))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/primary-job", replacePrimaryJob(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/primary-job/history", primaryJobHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/pause", workerRead(store, readWorkerPause))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/pause", replaceWorkerPause(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/pause/history", workerPauseHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/wake-location", workerRead(store, readWakeLocation))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/wake/report", getFleetWakeReport(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/wake/attention", getHostWakeAttention(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/wake/backlog", getHostWakeBacklog(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/wake/commands", getCommandWaits(store))
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/wake/commands/{blocker_id}/ended", reportCommandEnded(store, config))
	store.SetHostWakeStream(func(ctx context.Context, scope core.Scope, host, cursor string, limit int, includeJobIDs bool, deliver func(string, []byte) error, heartbeat func() error) error {
		return streamHostWakeAttention(ctx, store, scope, host, cursor, limit, includeJobIDs, deliver, heartbeat)
	})
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/wake/claims/{worker_id}", getHostWakeClaim(store))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/wake-location", claimWakeLocation(store))
	apiroutes.Client(mux).HandleFunc("DELETE /api/v1/projects/{project_id}/workers/{worker_id}/wake-location", clearWakeLocation(store))
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/workers/{worker_id}/wake-location/missing", reportMissingWakeChat(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/role-brief", workerRead(store, readRoleBrief))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/role-brief", replaceRoleBrief(store))
}

type job struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Title     string `json:"title"`
	Brief     string `json:"brief"`
	WorkerID  string `json:"worker_id"`
	Status    string `json:"status"`
	Revision  int64  `json:"revision"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type compactJob struct {
	ID                string   `json:"id"`
	Title             string   `json:"title"`
	WorkerID          string   `json:"worker_id"`
	Status            string   `json:"status"`
	Revision          int64    `json:"revision"`
	ProgressSummary   string   `json:"progress_summary"`
	Blocker           string   `json:"blocker"`
	ProgressTruncated bool     `json:"progress_truncated"`
	BlockerTruncated  bool     `json:"blocker_truncated"`
	Work              *jobWork `json:"work,omitempty"`
	// ClosedAs is done or dropped, with the drop's reason. Sent only on request.
	ClosedAs   string `json:"closed_as,omitempty"`
	DropReason string `json:"drop_reason,omitempty"`
}

type createRequest struct {
	Title    string `json:"title"`
	Brief    string `json:"brief"`
	WorkerID string `json:"worker_id"`
	Status   string `json:"status"`
	// Omitted when empty, so a retried older request still matches its receipt.
	DoneWhen     string `json:"done_when,omitempty"`
	NeedsCheck   bool   `json:"needs_check,omitempty"`
	ApprovedWork string `json:"approved_work,omitempty"`
	// AskedBy is the person who asked for the job, by name or ID.
	AskedBy string `json:"asked_by,omitempty"`
	// ShowVisitors lets signed-out visitors see the job. Left out, it is hidden.
	ShowVisitors bool `json:"show_visitors,omitempty"`
}

type editRequest struct {
	ExpectedRevision    int64             `json:"expected_revision"`
	Progress            *progressPatch    `json:"progress,omitempty"`
	Title               *string           `json:"title"`
	Brief               *string           `json:"brief"`
	WorkerID            *string           `json:"worker_id"`
	Status              *string           `json:"status"`
	AddBlocker          *jobblocker.Input `json:"add_blocker,omitempty"`
	ClearBlocker        *jobblocker.Clear `json:"clear_blocker,omitempty"`
	QuietTimeoutSeconds *int              `json:"quiet_timeout_seconds,omitempty"`
	WhatChanged         *whatChanged      `json:"what_changed,omitempty"`
	DoneWhen            *string           `json:"done_when,omitempty"`
	NeedsCheck          *bool             `json:"needs_check,omitempty"`
	Result              *resultInput      `json:"result,omitempty"`
	Check               *checkInput       `json:"check,omitempty"`
	ApprovedWork        *string           `json:"approved_work,omitempty"`
	CheckOffReason      *string           `json:"check_off_reason,omitempty"`
	AskedBy             *string           `json:"asked_by,omitempty"`
	ShowVisitors        *bool             `json:"show_visitors,omitempty"`
	Dropped             *dropInput        `json:"dropped,omitempty"`
	// question is set only by the job question code, never by a request.
	question *questionWait
}

type receipt struct {
	ID           string             `json:"id"`
	Revision     int64              `json:"revision"`
	Outcome      string             `json:"outcome"`
	WorkerNotice *core.WorkerNotice `json:"worker_notice,omitempty"`
}

type page struct {
	Items   []compactJob `json:"items"`
	Cursor  string       `json:"cursor,omitempty"`
	HasMore bool         `json:"has_more"`
}

type historyEntry struct {
	Revision  int64           `json:"revision"`
	ActorID   string          `json:"actor_id"`
	State     json.RawMessage `json:"state"`
	CreatedAt string          `json:"created_at"`
}

type historyPage struct {
	Items   []historyEntry `json:"items"`
	Cursor  string         `json:"cursor,omitempty"`
	HasMore bool           `json:"has_more"`
}

func createJob(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "invalid_query"); err != nil {
			core.WriteError(w, err)
			return
		}
		var req createRequest
		if err := core.ReadJSON(w, r, &req); err != nil {
			core.WriteError(w, err)
			return
		}
		req.Title = strings.TrimSpace(req.Title)
		req.WorkerID = strings.TrimSpace(req.WorkerID)
		if req.Status == "" {
			req.Status = "active"
		}
		if err := validateContent(req.Title, req.Brief, req.Status); err != nil {
			core.WriteError(w, err)
			return
		}
		if err := validateFinish(&req.DoneWhen, &req.ApprovedWork, nil, nil, nil, nil); err != nil {
			core.WriteError(w, err)
			return
		}
		if req.AskedBy = strings.TrimSpace(req.AskedBy); !validPerson(req.AskedBy) {
			core.WriteError(w, invalidPerson("asked_by"))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{
			Operation: "jobs.create", Target: "jobs", Key: key, Request: req,
		}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if req.WorkerID != "" {
				if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, req.WorkerID); err != nil {
					return nil, err
				}
			}
			return insertJob(ctx, tx, scope, req)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteNoticeReceipt(w, r, http.StatusCreated, result)
	}
}

func insertJob(ctx context.Context, tx *sql.Tx, scope core.Scope, req createRequest) (receipt, error) {
	now := timestamp()
	created := job{ID: core.NewID("job"), ProjectID: scope.ProjectID, Title: req.Title,
		Brief: req.Brief, WorkerID: req.WorkerID, Status: req.Status, Revision: 1,
		CreatedAt: now, UpdatedAt: now}
	if _, err := tx.ExecContext(ctx, `INSERT INTO jobs
				(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at)
				VALUES(?,?,?,?,NULLIF(?,''),?,1,?,?)`, created.ProjectID, created.ID, created.Title,
		created.Brief, created.WorkerID, created.Status, now, now); err != nil {
		return receipt{}, err
	}
	if created.WorkerID != "" {
		if err := core.RefreshJobUsage(ctx, tx, created.ProjectID, created.ID, time.Now()); err != nil {
			return receipt{}, err
		}
	}
	if created.Status == "parked" {
		if err := parkedWaitChanged(ctx, tx, created, nil, nil, time.Now()); err != nil {
			return receipt{}, err
		}
	}
	if err := seedEmptyProgress(ctx, tx, created); err != nil {
		return receipt{}, err
	}
	if err := appendHistory(ctx, tx, scope, created); err != nil {
		return receipt{}, err
	}
	if err := startFinish(ctx, tx, scope, created, req); err != nil {
		return receipt{}, err
	}
	if req.AskedBy != "" {
		if _, err := setRequester(ctx, tx, scope, created.ID, req.AskedBy, now); err != nil {
			return receipt{}, err
		}
	}
	if req.ShowVisitors {
		if _, err := setShownToVisitors(ctx, tx, scope.ProjectID, created.ID, true); err != nil {
			return receipt{}, err
		}
	}
	if err := core.AppendEvent(ctx, tx, scope, "job.created", created.ID, 1,
		map[string]string{"status": created.Status, "worker_id": created.WorkerID, "creator_worker_id": scope.WorkerID}); err != nil {
		return receipt{}, err
	}
	if err := appendAssignmentEvents(ctx, tx, scope, "", created); err != nil {
		return receipt{}, err
	}
	if err := appendReadyEvent(ctx, tx, scope, "", "", created); err != nil {
		return receipt{}, err
	}
	result := receipt{ID: created.ID, Revision: 1, Outcome: "created"}
	if created.Status != "completed" {
		var err error
		if result.WorkerNotice, err = core.NoticeForJob(ctx, tx, scope, created.WorkerID); err != nil {
			return receipt{}, err
		}
	}
	return result, nil
}

func jobsListSource(workerID, status string) string {
	if workerID != "" && status != "" {
		return "jobs INDEXED BY " + workerStatusIndexName
	}
	return "jobs"
}

// closedPosition is a place in the closed jobs, latest closed first.
type closedPosition struct{ Moment, ID string }

func listJobs(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "invalid_query", "limit", "cursor", "worker_id", "status", "view"); err != nil {
			core.WriteError(w, err)
			return
		}
		limit, err := core.PageLimit(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		workerID := strings.TrimSpace(r.URL.Query().Get("worker_id"))
		status := r.URL.Query().Get("status")
		latest := r.URL.Query().Has("view")
		if latest && (r.URL.Query().Get("view") != "latest" || !wantsJobFinish(r) || status != "active") {
			core.WriteError(w, core.Fail("invalid_query", "Use view=latest with active jobs and work details.", http.StatusBadRequest))
			return
		}
		if status != "" && status != "open" && !validStatuses[status] {
			core.WriteError(w, core.Fail("invalid_status", "status is not supported", http.StatusBadRequest))
			return
		}
		filter, err := json.Marshal([]string{scope.ProjectID, workerID, status})
		if err != nil {
			core.WriteError(w, core.Fail("invalid_filter", "job filter is invalid", http.StatusBadRequest))
			return
		}
		filterKey := string(filter)
		switch status {
		case "open":
			filterKey = "jobs-open-v1:" + filterKey
		case "completed":
			filterKey = "jobs-closed-v1:" + filterKey
		}
		after, err := store.ParseCursor(scope, filterKey, r.URL.Query().Get("cursor"))
		if err != nil {
			core.WriteError(w, err)
			return
		}
		query := ""
		var args []any
		if status == "open" {
			afterStatus, afterID := "", ""
			if after != "" {
				var position []string
				if json.Unmarshal([]byte(after), &position) != nil || len(position) != 2 || !validStatuses[position[0]] || position[0] == "completed" || position[1] == "" || len(position[1]) > 128 || !utf8.ValidString(position[1]) || strings.TrimSpace(position[1]) != position[1] || strings.IndexFunc(position[1], unicode.IsControl) >= 0 {
					core.WriteError(w, core.Fail("invalid_cursor", "Use a valid cursor from this open job list.", http.StatusBadRequest))
					return
				}
				afterStatus, afterID = position[0], position[1]
			}
			var branches []string
			for _, selectedStatus := range []string{"active", "blocked", "parked"} {
				if selectedStatus < afterStatus {
					continue
				}
				branch := `SELECT id,title,COALESCE(worker_id,'') AS worker_id,status,revision,project_id FROM ` + jobsListSource(workerID, selectedStatus) + ` WHERE project_id=? AND status=?`
				args = append(args, scope.ProjectID, selectedStatus)
				if selectedStatus == afterStatus {
					branch += ` AND id>?`
					args = append(args, afterID)
				}
				if workerID != "" {
					branch += ` AND worker_id=?`
					args = append(args, workerID)
				}
				branch += ` ORDER BY id LIMIT ?`
				args = append(args, limit+1)
				branches = append(branches, `SELECT * FROM (`+branch+`)`)
			}
			// Bound each indexed status seek before merging, including when a
			// page crosses statuses. Completed jobs never enter the candidates.
			query = `SELECT *,'' AS moment FROM (` + strings.Join(branches, ` UNION ALL `) + `) ORDER BY status,id LIMIT ?`
			args = append(args, limit+1)
		} else if status == "completed" {
			var from closedPosition
			if after != "" && json.Unmarshal([]byte(after), &from) != nil {
				core.WriteError(w, core.Fail("invalid_cursor", "Use a cursor from this list of closed jobs.", http.StatusBadRequest))
				return
			}
			source := jobsListSource(workerID, status)
			// Every closed job's time is worked out once, before sorting.
			query = `WITH closed AS MATERIALIZED (SELECT j.id,j.title,COALESCE(j.worker_id,'') AS worker_id,j.status,j.revision,j.project_id,` + closedAtSQL + ` AS at FROM ` + strings.Replace(source, "jobs", "jobs j", 1) + ` WHERE j.project_id=? AND j.status='completed'`
			args = []any{scope.ProjectID}
			if workerID != "" {
				query += ` AND j.worker_id=?`
				args = append(args, workerID)
			}
			query += `) SELECT id,title,worker_id,status,revision,project_id,` + momentOf("at") + ` AS moment FROM closed WHERE ?='' OR (moment,id)<(?,?) ORDER BY moment DESC,id DESC LIMIT ?`
			args = append(args, from.Moment, from.Moment, from.ID, limit+1)
		} else {
			query = `SELECT id,title,COALESCE(worker_id,'') AS worker_id,status,revision,project_id,'' AS moment FROM ` + jobsListSource(workerID, status) + ` WHERE project_id=? AND id>?`
			args = []any{scope.ProjectID, after}
			if workerID != "" {
				query += ` AND worker_id=?`
				args = append(args, workerID)
			}
			if status != "" {
				query += ` AND status=?`
				args = append(args, status)
			}
			query += ` ORDER BY id LIMIT ?`
			args = append(args, limit+1)
		}
		query = `WITH selected AS (` + query + `) SELECT s.id,s.title,s.worker_id,s.status,s.revision,CASE WHEN typeof(p.summary)='text' AND length(CAST(p.summary AS BLOB))<=8192 THEN p.summary END,` + blockerPreviewSQL("s.project_id", "s.id") + `,p.job_revision,s.moment FROM selected s LEFT JOIN job_progress p ON p.project_id=s.project_id AND p.job_id=s.id`
		switch status {
		case "open":
			query += ` ORDER BY s.status,s.id`
		case "completed":
			query += ` ORDER BY s.moment DESC,s.id DESC`
		default:
			query += ` ORDER BY s.id`
		}
		result := page{Items: make([]compactJob, 0, limit)}
		lastID, lastStatus, lastMoment := "", "", ""
		// Keep the page and its work and closing details on the same revision.
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var item compactJob
				var summary, blocker sql.NullString
				var progressRevision sql.NullInt64
				var moment string
				if err := rows.Scan(&item.ID, &item.Title, &item.WorkerID, &item.Status, &item.Revision, &summary, &blocker, &progressRevision, &moment); err != nil {
					return err
				}
				if len(result.Items) == limit {
					result.HasMore = true
					break
				}
				if !summary.Valid || !blocker.Valid || !progressRevision.Valid || progressRevision.Int64 < 1 || progressRevision.Int64 > item.Revision || !validCheckpointText(summary.String, 8<<10, false) || !validCheckpointText(blocker.String, 4<<10, false) {
					return progressUnavailable()
				}
				item.ProgressSummary, item.ProgressTruncated = deliveryPreview(summary.String)
				item.Blocker, item.BlockerTruncated = deliveryPreview(blocker.String)
				lastID, lastStatus, lastMoment = item.ID, item.Status, moment
				result.Items = append(result.Items, item)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if !wantsJobFinish(r) || len(result.Items) == 0 {
				return nil
			}
			ids := make([]string, len(result.Items))
			for i, item := range result.Items {
				ids[i] = item.ID
			}

			work, err := readJobWork(ctx, tx, scope.ProjectID, ids, time.Now())
			for i := range result.Items {
				result.Items[i].Work = work[result.Items[i].ID]
			}
			if err != nil || latest || !wantsJobClosing(r) {
				return err
			}
			closings, err := readClosings(ctx, tx, scope.ProjectID, ids)
			for i := range result.Items {
				closing := closings[result.Items[i].ID]
				result.Items[i].ClosedAs, result.Items[i].DropReason = closing.closedAs, closing.reason
			}
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if result.HasMore && lastID != "" {
			after := lastID
			switch status {
			case "open":
				position, _ := json.Marshal([]string{lastStatus, lastID})
				after = string(position)
			case "completed":
				position, _ := json.Marshal(closedPosition{Moment: lastMoment, ID: lastID})
				after = string(position)
			}
			result.Cursor = store.Cursor(scope, filterKey, after)
		}
		if latest {
			// Preserve the original ID cursor and candidate count. The five
			// newest overall must be among the five newest on each page.
			// Work times are whole UTC seconds. Keep ID order on ties.
			count := len(result.Items)
			for _, item := range result.Items {
				if item.Work == nil {
					core.WriteError(w, progressUnavailable())
					return
				}
			}
			slices.SortStableFunc(result.Items, func(a, b compactJob) int {
				return strings.Compare(b.Work.LastMovedAt, a.Work.LastMovedAt)
			})
			result.Items = result.Items[:min(5, count)]
			for i := range result.Items {
				item := &result.Items[i]
				item.ProgressSummary, item.Blocker = "", ""
				item.ProgressTruncated, item.BlockerTruncated = false, false
				item.Work.ApprovedWork, item.Work.ApprovedBy = "", ""
			}
			core.WriteViewJSON(w, r, struct {
				page
				PageCount int `json:"page_count"`
			}{result, count})
			return
		}
		core.WriteViewJSON(w, r, result)
	}
}

func getJob(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "invalid_query"); err != nil {
			core.WriteError(w, err)
			return
		}
		var item currentJob
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			item, err = readCurrentJob(ctx, tx, store, scope, r.PathValue("job_id"))
			if err == nil && wantsJobWriters(r) {
				item.CreatedBy, item.InstructionsBy, err = readJobWriters(ctx, tx, item.job)
			}
			if err == nil && wantsJobQuestions(r) {
				item.Questions, err = readJobQuestions(ctx, tx, scope.ProjectID, item.ID)
				if err == nil && !wantsJobPeople(r) {
					withoutWriters(item.Questions)
				}
			}
			if err == nil && wantsJobFiles(r) {
				item.Files, err = readJobFiles(ctx, tx, scope.ProjectID, item.ID)
			}
			if err == nil && wantsJobPeople(r) {
				item.AskedBy, err = readRequester(ctx, tx, scope.ProjectID, item.ID)
			}
			if err == nil && wantsJobVisitors(r) {
				var shown bool
				shown, err = shownToVisitors(ctx, tx, scope.ProjectID, item.ID)
				item.ShowVisitors = &shown
			}
			if err == nil && wantsJobFinish(r) {
				item.Finish, err = readJobFinish(ctx, tx, scope.ProjectID, item.ID, wantsJobClosing(r))
			}
			if err == nil && wantsJobSummaryRevision(r) {
				var summary Summary
				summary, err = ReadSummary(ctx, tx, scope.ProjectID, item.ID)
				item.SummaryRevision = &summary.Revision
			}
			if err == nil && wantsJobFinish(r) {
				var work map[string]*jobWork
				work, err = readJobWork(ctx, tx, scope.ProjectID, []string{item.ID}, time.Now())
				item.Work = work[item.ID]
			}
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		writeProgressJSON(w, item, maxJobContext)
	}
}

func editJob(store *core.Store, config registration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "invalid_query"); err != nil {
			core.WriteError(w, err)
			return
		}
		var req editRequest
		if err := core.ReadJSONLimit(w, r, &req, 384<<10); err != nil {
			core.WriteError(w, err)
			return
		}
		normalizeEdit(&req)
		if err := validateEdit(req); err != nil {
			core.WriteError(w, err)
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		jobID := r.PathValue("job_id")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{
			Operation: "jobs.edit", Target: jobID, Key: key, Request: req,
		}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			return applyJobEdit(ctx, tx, scope, jobID, req, config)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteNoticeReceipt(w, r, http.StatusOK, result)
	}
}

func applyJobEdit(ctx context.Context, tx *sql.Tx, scope core.Scope, jobID string, req editRequest, config registration) (receipt, error) {
	// Existing receipts replay before this callback, including historical empty patches.
	return applyJobChange(ctx, tx, scope, jobID, req, config, nil)
}

func applyJobChange(ctx context.Context, tx *sql.Tx, scope core.Scope, jobID string, req editRequest, config registration, resolution *jobblocker.Resolution) (receipt, error) {
	if p := req.Progress; p != nil && p.Summary == nil && p.Next == nil && p.Evidence == nil {
		return receipt{}, core.Fail("empty_edit", "progress must include at least one editable field", http.StatusBadRequest)
	}
	current, err := readJob(ctx, tx, scope.ProjectID, jobID)
	if err != nil {
		return receipt{}, err
	}
	if current.Revision != req.ExpectedRevision {
		return receipt{}, revisionConflict(current.Revision)
	}
	previousProgress, _, err := readProgress(ctx, tx, scope.ProjectID, jobID, current.Revision)
	if err != nil {
		return receipt{}, err
	}
	nextProgress := applyProgressPatch(previousProgress, req.Progress)
	if !validProgress(nextProgress) {
		return receipt{}, core.Fail("validation_failed", "Progress exceeds its content limits.", 400)
	}
	next := current
	if req.Title != nil {
		next.Title = *req.Title
	}
	if req.Brief != nil {
		next.Brief = *req.Brief
	}
	if req.WorkerID != nil {
		next.WorkerID = *req.WorkerID
	}
	if req.Status != nil {
		next.Status = *req.Status
	}
	before, err := readBlockers(ctx, tx, scope.ProjectID, jobID)
	if err != nil {
		return receipt{}, err
	}
	entries := before
	switch {
	case req.AddBlocker != nil:
		id := core.NewID("blocker")
		if req.question != nil {
			id = req.question.blockerID
		}
		if err = addJobBlocker(ctx, tx, next, before, *req.AddBlocker, id); err != nil {
			return receipt{}, err
		}
		if entries, err = readBlockers(ctx, tx, scope.ProjectID, jobID); err != nil {
			return receipt{}, err
		}
	case req.ClearBlocker != nil:
		index := slices.IndexFunc(before, func(b jobblocker.Entry) bool { return b.ID == req.ClearBlocker.ID })
		if index < 0 {
			return receipt{}, core.Fail("not_found", "This job has no live blocker with that ID.", http.StatusNotFound)
		}
		if resolution == nil {
			resolution, err = manualBlockerResolution(before[index], *req.ClearBlocker)
			if err != nil {
				return receipt{}, err
			}
		} else {
			resolution.Blocker = before[index]
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM job_typed_blockers WHERE project_id=? AND job_id=? AND id=?`,
			scope.ProjectID, jobID, req.ClearBlocker.ID); err != nil {
			return receipt{}, err
		}
		entries = slices.Delete(slices.Clone(before), index, index+1)
	}
	changedAt := time.Now().UTC()
	previousFinish, err := readFinish(ctx, tx, scope.ProjectID, jobID)
	if err != nil {
		return receipt{}, err
	}
	note, err := ReadSummary(ctx, tx, scope.ProjectID, jobID)
	if err != nil {
		return receipt{}, err
	}
	if req.WhatChanged != nil {
		if want := req.WhatChanged.ExpectedRevision; want != nil && *want != note.Revision {
			return receipt{}, &core.Error{Code: "summary_revision_conflict", Message: "Reload the current summary before replacing it.", Status: 409, Details: map[string]any{"current_revision": note.Revision}}
		}
	}
	change, err := planChange(ctx, tx, scope.ProjectID, jobID, req.WhatChanged, note)
	if err != nil {
		return receipt{}, err
	}
	finish, logged, err := applyFinishEdit(ctx, tx, scope, previousFinish, current, &next, req, change.listed, changedAt.Format(time.RFC3339Nano))
	if err != nil {
		return receipt{}, err
	}
	finalClear := len(before) > 0 && len(entries) == 0
	if next.Status != "parked" && next.Status != "completed" && len(entries) > 0 && entries[0].Kind == jobblocker.Idea {
		return receipt{}, invalidBlocker("Clear the idea when starting the job.")
	}
	if next.Status == "active" && len(entries) > 0 {
		next.Status = "blocked"
	} else if finalClear && req.Status == nil && next.Status == "blocked" {
		next.Status = "active"
	}
	if current.Status != "completed" && next.Status == "completed" {
		if err := checkNoOpenQuestions(ctx, tx, scope.ProjectID, jobID); err != nil {
			return receipt{}, err
		}
	}
	previousTimeout, err := readQuietTimeout(ctx, tx, scope.ProjectID, jobID)
	if err != nil {
		return receipt{}, err
	}
	timeout := previousTimeout
	if req.QuietTimeoutSeconds != nil {
		timeout = *req.QuietTimeoutSeconds
	}
	progressChanged := !reflect.DeepEqual(previousProgress, nextProgress)
	if next.WorkerID != "" {
		checkWorker := core.CheckWorker
		if next.WorkerID != current.WorkerID || next.Status != "completed" {
			checkWorker = core.CheckActiveWorker
		}
		if err := checkWorker(ctx, tx, scope.ProjectID, next.WorkerID); err != nil {
			return receipt{}, err
		}
	}
	requesterChanged := false
	if req.AskedBy != nil {
		if requesterChanged, err = setRequester(ctx, tx, scope, jobID, *req.AskedBy, changedAt.Format(time.RFC3339Nano)); err != nil {
			return receipt{}, err
		}
	}
	visitorsChanged := false
	if req.ShowVisitors != nil {
		if visitorsChanged, err = setShownToVisitors(ctx, tx, scope.ProjectID, jobID, *req.ShowVisitors); err != nil {
			return receipt{}, err
		}
	}
	if next == current && !requesterChanged && !visitorsChanged && len(before) == len(entries) && !progressChanged && timeout == previousTimeout && !change.write && !change.resize && len(logged) == 0 && reflect.DeepEqual(previousFinish, finish) {
		return receipt{ID: current.ID, Revision: current.Revision, Outcome: "unchanged"}, nil
	}
	if current.Revision == math.MaxInt64 {
		return receipt{}, revisionConflict(current.Revision)
	}
	if err := clearReassignedPrimary(ctx, tx, scope, current, next); err != nil {
		return receipt{}, err
	}
	next.Revision++
	next.UpdatedAt = changedAt.Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET title=?,brief=?,worker_id=NULLIF(?,''),status=?,revision=?,updated_at=?
				WHERE project_id=? AND id=? AND revision=?`, next.Title, next.Brief, next.WorkerID, next.Status,
		next.Revision, next.UpdatedAt, scope.ProjectID, jobID, current.Revision)
	if err != nil {
		return receipt{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return receipt{}, err
	}
	if n != 1 {
		latest, err := readJob(ctx, tx, scope.ProjectID, jobID)
		if err != nil {
			return receipt{}, err
		}
		return receipt{}, revisionConflict(latest.Revision)
	}
	if progressChanged {
		if err := storeProgress(ctx, tx, next, nextProgress, core.NewID("job_progress"), scope.PrincipalID, scope.WorkerID, next.UpdatedAt); err != nil {
			return receipt{}, err
		}
	}
	// How the job closed is stored first: a dropped job takes no new entries.
	if !reflect.DeepEqual(previousFinish, finish) {
		if err := storeFinish(ctx, tx, scope.ProjectID, jobID, finish); err != nil {
			return receipt{}, err
		}
	}
	if change.write {
		if note.Revision == math.MaxInt64 {
			return receipt{}, core.Fail("invalid_revision", "The current summary revision cannot advance.", 409)
		}
		if err := storeSummary(ctx, tx, scope, note.Revision+1, next.Revision, jobID, change.title, change.body, change.size, next.UpdatedAt); err != nil {
			return receipt{}, err
		}
	} else if change.resize {
		if err := resizeChange(ctx, tx, scope.ProjectID, jobID, change); err != nil {
			return receipt{}, err
		}
	}
	moves := movesLogged(current, next, req, before, entries, resolution)
	if err := appendLog(ctx, tx, scope, next, append(logged, moves...)); err != nil {
		return receipt{}, err
	}
	if req.Check != nil && !req.Check.passes() {
		if err := tellCheckDiffers(ctx, tx, scope, next, finish); err != nil {
			return receipt{}, err
		}
	}
	// The clock is when the job last moved, whatever its status is.
	resetQuiet := progressChanged || len(logged) > 0 || finalClear || next.WorkerID != current.WorkerID || next.Status != current.Status
	if resetQuiet || timeout != previousTimeout {
		quietSince := int64(0)
		if resetQuiet {
			quietSince = changedAt.Unix()
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO job_wait_clocks(project_id,job_id,quiet_since_unix,quiet_timeout_seconds)
			VALUES(?,?,?,?) ON CONFLICT(project_id,job_id) DO UPDATE SET
			quiet_since_unix=CASE WHEN excluded.quiet_since_unix>0 THEN excluded.quiet_since_unix ELSE job_wait_clocks.quiet_since_unix END,
			quiet_timeout_seconds=excluded.quiet_timeout_seconds`, scope.ProjectID, jobID, quietSince, timeout); err != nil {
			return receipt{}, err
		}
	}
	if err := appendBlockerHistory(ctx, tx, scope, next, nextProgress, entries, timeout, resolution); err != nil {
		return receipt{}, err
	}
	updated := map[string]string{"status": next.Status, "worker_id": next.WorkerID}
	briefWriter := scope.WorkerID
	if next.Brief == current.Brief {
		if briefWriter, err = readBriefWriter(ctx, tx, current); err != nil {
			return receipt{}, err
		}
	}
	if briefWriter != "" {
		updated["brief_writer_worker_id"] = briefWriter
	}
	if err := core.AppendEvent(ctx, tx, scope, "job.updated", next.ID, next.Revision, updated); err != nil {
		return receipt{}, err
	}
	if err := appendAssignmentEvents(ctx, tx, scope, current.WorkerID, next); err != nil {
		return receipt{}, err
	}
	if current.WorkerID != next.WorkerID {
		if err := deliverPendingReplies(ctx, tx, scope, next); err != nil {
			return receipt{}, err
		}
	}
	if current.WorkerID != next.WorkerID || current.Status != next.Status {
		if err := inbox.MoveJobMessages(ctx, tx, scope, next.ID); err != nil {
			return receipt{}, err
		}
	}
	// An answer that also makes the job ready is one notice, not two or three.
	told := req.question != nil && req.question.assigneeTold
	if !told {
		if err := appendReadyEvent(ctx, tx, scope, current.WorkerID, current.Status, next); err != nil {
			return receipt{}, err
		}
	}
	if (current.Status == "parked" || next.Status == "parked") && (next.Status != current.Status || len(before) != len(entries)) {
		if err := parkedWaitChanged(ctx, tx, next, entries, resolution, changedAt); err != nil {
			return receipt{}, err
		}
	}
	if finalClear && next.Status == "active" && !told {
		if err := recordUnblockMessage(ctx, tx, scope, next, resolution); err != nil {
			return receipt{}, err
		}
	} else if resolution != nil && next.Status == "blocked" {
		if err := recordCommandEnded(ctx, tx, scope, next, resolution); err != nil {
			return receipt{}, err
		}
	}
	// Track the new worker and any named waits before opening a notice.
	if next.Status == "completed" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM job_usage_holds WHERE project_id=? AND job_id=?`, scope.ProjectID, jobID); err != nil {
			return receipt{}, err
		}
	} else if current.WorkerID != next.WorkerID || current.Status != next.Status || len(before) != len(entries) {
		if err := core.RefreshJobUsage(ctx, tx, scope.ProjectID, jobID, changedAt); err != nil {
			return receipt{}, err
		}
	}
	if config.blockerCondition != nil {
		hadWait, hasWait := hasOwnerWait(current, before), hasOwnerWait(next, entries)
		if hadWait != hasWait {
			if err := config.blockerCondition(ctx, tx, scope, next.ID, hasWait); err != nil {
				return receipt{}, err
			}
		}
	}
	projection := config.publicProjection
	if current.Status != "completed" && next.Status == "completed" {
		if err := releaseDependents(ctx, tx, scope, next.ID, finish, config); err != nil {
			return receipt{}, err
		}
	}
	if (current.WorkerID != next.WorkerID || current.Status != next.Status) && projection != nil {
		if err := projection(ctx, tx, scope.ProjectID, jobID); err != nil {
			return receipt{}, err
		}
	}
	result := receipt{ID: next.ID, Revision: next.Revision, Outcome: "updated"}
	if next.Status != "completed" && (current.WorkerID != next.WorkerID || current.Status != next.Status) {
		if result.WorkerNotice, err = core.NoticeForJob(ctx, tx, scope, next.WorkerID); err != nil {
			return receipt{}, err
		}
	}
	return result, nil
}

func jobHistory(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "invalid_query", "limit", "cursor"); err != nil {
			core.WriteError(w, err)
			return
		}
		jobID := r.PathValue("job_id")
		if _, err := readJob(r.Context(), store.DB(), scope.ProjectID, jobID); err != nil {
			core.WriteError(w, err)
			return
		}
		limit, err := core.PageLimit(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		filter := "job-history:" + scope.ProjectID + ":" + jobID
		after, err := store.ParseCursor(scope, filter, r.URL.Query().Get("cursor"))
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var afterRevision int64
		if after != "" {
			afterRevision, err = strconv.ParseInt(after, 10, 64)
			if err != nil || afterRevision < 1 {
				core.WriteError(w, core.Fail("invalid_cursor", "Use a valid cursor from this job history.", http.StatusBadRequest))
				return
			}
		}
		// Refuse damaged oversized stored text without materializing it in Go.
		query := `SELECT revision,actor_id,CASE WHEN typeof(state_json)='text' AND length(CAST(state_json AS BLOB))<=? THEN state_json END,created_at FROM job_history WHERE project_id=? AND job_id=? AND revision>? ORDER BY revision LIMIT ?`
		rows, err := store.DB().QueryContext(r.Context(), query, maxJobContext, scope.ProjectID, jobID, afterRevision, limit+1)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		defer rows.Close()
		result := historyPage{Items: make([]historyEntry, 0, limit)}
		var last int64
		encodedItems := 0
		for rows.Next() {
			var item historyEntry
			var state sql.NullString
			if err := rows.Scan(&item.Revision, &item.ActorID, &state, &item.CreatedAt); err != nil {
				core.WriteError(w, err)
				return
			}
			if len(result.Items) == limit {
				result.HasMore = true
				break
			}
			item.State = json.RawMessage(state.String)
			if !state.Valid || !validStoredJobHistory(item, scope.ProjectID, jobID) {
				core.WriteError(w, jobHistoryUnavailable())
				return
			}
			encoded, err := json.Marshal(item)
			if err != nil {
				core.WriteError(w, jobHistoryUnavailable())
				return
			}
			// Reserve the exact continuation envelope for this candidate page.
			// The final page can only be smaller, as it omits the cursor.
			envelope, err := json.Marshal(historyPage{Items: []historyEntry{}, HasMore: true, Cursor: store.Cursor(scope, filter, fmt.Sprint(item.Revision))})
			if err != nil {
				core.WriteError(w, jobHistoryUnavailable())
				return
			}
			separators := len(result.Items)
			if len(envelope)+encodedItems+len(encoded)+separators+1 > maxProgressHistory {
				if len(result.Items) == 0 {
					core.WriteError(w, jobHistoryUnavailable())
					return
				}
				result.HasMore = true
				break
			}
			encodedItems += len(encoded)
			last = item.Revision
			result.Items = append(result.Items, item)
		}
		if err := rows.Err(); err != nil {
			core.WriteError(w, err)
			return
		}
		if result.HasMore && last > 0 {
			result.Cursor = store.Cursor(scope, filter, fmt.Sprint(last))
		}
		writeProgressJSON(w, result, maxProgressHistory)
	}
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readJob(ctx context.Context, db queryer, projectID, id string) (job, error) {
	var item job
	err := db.QueryRowContext(ctx, `SELECT id,project_id,title,brief,COALESCE(worker_id,''),status,revision,created_at,updated_at
		FROM jobs WHERE project_id=? AND id=?`, projectID, id).Scan(&item.ID, &item.ProjectID, &item.Title, &item.Brief,
		&item.WorkerID, &item.Status, &item.Revision, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return job{}, core.Fail("not_found", "job was not found", http.StatusNotFound)
	}
	if err != nil {
		return job{}, err
	}
	return item, nil
}

func appendHistory(ctx context.Context, tx *sql.Tx, scope core.Scope, item job) error {
	p, _, err := readProgress(ctx, tx, item.ProjectID, item.ID, item.Revision)
	if err != nil {
		return err
	}
	return appendBlockerHistory(ctx, tx, scope, item, p, nil, 0, nil)
}

func appendBlockerHistory(ctx context.Context, tx *sql.Tx, scope core.Scope, item job, p progress, entries []jobblocker.Entry, timeout int, resolution *jobblocker.Resolution) error {
	state, err := json.Marshal(struct {
		job
		Progress            progress               `json:"progress"`
		Blockers            []jobblocker.Entry     `json:"blockers,omitempty"`
		QuietTimeoutSeconds int                    `json:"quiet_timeout_seconds,omitempty"`
		ClearedBlocker      *jobblocker.Resolution `json:"cleared_blocker,omitempty"`
	}{item, p, entries, timeout, resolution})
	if err != nil {
		return core.Fail("internal_error", "could not record job history", http.StatusInternalServerError)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO job_history(project_id,job_id,revision,actor_id,state_json,created_at) VALUES(?,?,?,?,?,?)`,
		item.ProjectID, item.ID, item.Revision, scope.PrincipalID, string(state), item.UpdatedAt)
	if err != nil {
		return err
	}
	return nil
}

func validateContent(title, brief, status string) error {
	if title == "" || len(title) > maxTitle {
		return core.Fail("invalid_title", "title must contain 1 to 240 bytes", http.StatusBadRequest)
	}
	if len(brief) > maxBrief {
		return core.Fail("invalid_brief", "brief exceeds 32768 bytes", http.StatusBadRequest)
	}
	if !validStatuses[status] {
		return core.Fail("invalid_status", "status is not supported", http.StatusBadRequest)
	}
	return nil
}

func validateEdit(req editRequest) error {
	if req.ExpectedRevision < 1 {
		return core.Fail("invalid_revision", "expected_revision must be at least 1", http.StatusBadRequest)
	}
	if req.Title == nil && req.Brief == nil && req.WorkerID == nil && req.Status == nil && req.Progress == nil && req.AddBlocker == nil && req.ClearBlocker == nil && req.QuietTimeoutSeconds == nil && req.WhatChanged == nil &&
		req.DoneWhen == nil && req.NeedsCheck == nil && req.Result == nil && req.Check == nil && req.ApprovedWork == nil && req.CheckOffReason == nil && req.AskedBy == nil && req.ShowVisitors == nil && req.Dropped == nil {
		return core.Fail("empty_edit", "at least one editable field is required", http.StatusBadRequest)
	}
	if req.Title != nil && (*req.Title == "" || len(*req.Title) > maxTitle) {
		return core.Fail("invalid_title", "title must contain 1 to 240 bytes", http.StatusBadRequest)
	}
	if req.Brief != nil && len(*req.Brief) > maxBrief {
		return core.Fail("invalid_brief", "brief exceeds 32768 bytes", http.StatusBadRequest)
	}
	if req.Status != nil && !validStatuses[*req.Status] {
		return core.Fail("invalid_status", "status is not supported", http.StatusBadRequest)
	}
	if req.AddBlocker != nil && (req.ClearBlocker != nil || !req.AddBlocker.Valid()) ||
		req.ClearBlocker != nil && !req.ClearBlocker.Valid() {
		return invalidBlocker("Supply one valid blocker to add or clear.")
	}
	if err := validateClosing(req); err != nil {
		return err
	}
	if req.WhatChanged != nil && req.WhatChanged.ExpectedRevision != nil && (*req.WhatChanged.ExpectedRevision < 0 || *req.WhatChanged.ExpectedRevision == math.MaxInt64) {
		return core.Fail("invalid_revision", "what_changed.expected_revision must be the current summary revision (0 when there is none).", http.StatusBadRequest)
	}
	if err := validateFinish(req.DoneWhen, req.ApprovedWork, req.CheckOffReason, req.NeedsCheck, req.Result, req.Check); err != nil {
		return err
	}
	if req.AskedBy != nil && !validPerson(*req.AskedBy) {
		return invalidPerson("asked_by")
	}
	if req.QuietTimeoutSeconds != nil && (*req.QuietTimeoutSeconds < 0 || *req.QuietTimeoutSeconds > jobblocker.MaxQuietSeconds) {
		return invalidBlocker("Use quiet_timeout_seconds from 0 through 2592000.")
	}
	return nil
}

func revisionConflict(currentRevision int64) error {
	return &core.Error{
		Code:    "revision_conflict",
		Message: "job has changed; reload before editing",
		Status:  http.StatusConflict,
		Details: map[string]int64{"current_revision": currentRevision},
	}
}

func normalizeEdit(req *editRequest) {
	if req.Title != nil {
		value := strings.TrimSpace(*req.Title)
		req.Title = &value
	}
	if req.WorkerID != nil {
		value := strings.TrimSpace(*req.WorkerID)
		req.WorkerID = &value
	}
	if req.AskedBy != nil {
		value := strings.TrimSpace(*req.AskedBy)
		req.AskedBy = &value
	}
}

func timestamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }
