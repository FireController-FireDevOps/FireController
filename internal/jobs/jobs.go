// Package jobs implements the scoped, durable basic-jobs API.
package jobs

import (
	"context"
	"crypto/sha256"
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
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const (
	maxTitle = 240
	maxBrief = 32 * 1024
)

var validStatuses = map[string]bool{
	"active": true, "parked": true, "blocked": true, "completed": true,
}

type registration struct {
	publicProjection func(context.Context, *sql.Tx, string, []string) error
}

type Option func(*registration)

// WithPublicProjection supplies the optional publication owner's transactional
// refresh. Only assignment/status changes can affect approved job cards.
func WithPublicProjection(refresh func(context.Context, *sql.Tx, string, []string) error) Option {
	return func(r *registration) { r.publicProjection = refresh }
}

// Register mounts the basic jobs API on the shared project API mux.
func Register(mux apiroutes.Registrar, store *core.Store, options ...Option) {
	var config registration
	for _, option := range options {
		option(&config)
	}
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/wake/report", getFleetWakeReport(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/wake-location", getWakeLocation(store))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/wake-location", claimWakeLocation(store))
	apiroutes.Client(mux).HandleFunc("DELETE /api/v1/projects/{project_id}/workers/{worker_id}/wake-location", clearWakeLocation(store))
	apiroutes.Private(mux).HandleFunc("PUT /api/v1/projects/{project_id}/wake/approvals/{worker_id}", approveWakeLocation(store))
	apiroutes.Private(mux).HandleFunc("GET /api/v1/projects/{project_id}/wake/attention", getHostWakeAttention(store))
	apiroutes.Private(mux).HandleFunc("GET /api/v1/projects/{project_id}/wake/claims/{worker_id}", getHostWakeClaim(store))
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/notes", createNote(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/notes", listNotes(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/notes/{note_id}", getNote(store))
	apiroutes.Client(mux).HandleFunc("PATCH /api/v1/projects/{project_id}/notes/{note_id}", patchNote(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/notes/{note_id}/history", noteHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/notes/{note_id}/history/{revision}", getNoteRevision(store))
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/jobs", createJob(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs", listJobs(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/delivery", delivery(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/delivery", workerDeliveryConsole(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}", getJob(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/status", snapshotRead(store, maxJobStatusResponseBytes, getJobStatus))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/summary", snapshotRead(store, 0, ReadSummary))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/jobs/{job_id}/summary", replaceSummary(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/summary/history", summaryHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/summary/history/{revision}", getSummaryRevision(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/changes", listChanges(store))
	apiroutes.Client(mux).HandleFunc("PATCH /api/v1/projects/{project_id}/jobs/{job_id}", editJob(store, config.publicProjection))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/history", jobHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/history/{revision}", getJobRevision(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/progress/history", currentProgressHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/updates", updateHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/checklist", snapshotRead(store, maxCurrentChecklist, getChecklist))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/jobs/{job_id}/checklist", replaceChecklist(store))
	apiroutes.Client(mux).HandleFunc("PATCH /api/v1/projects/{project_id}/jobs/{job_id}/checklist/items/{item_id}", updateChecklistItem(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/checklist/history", checklistHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/checkpoints/latest", latestCheckpoint(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/checkpoints", checkpointHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/primary-job", workerRead(store, readPrimaryJob))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/primary-job", replacePrimaryJob(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/primary-job/history", primaryJobHistory(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/role-brief", getRoleBrief(store))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/role-brief", replaceRoleBrief(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/pause", workerRead(store, readWorkerPause))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/pause", replaceWorkerPause(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/workers/{worker_id}/pause/history", workerPauseHistory(store))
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
	ID                string `json:"id"`
	Title             string `json:"title"`
	WorkerID          string `json:"worker_id"`
	Status            string `json:"status"`
	Revision          int64  `json:"revision"`
	ProgressSummary   string `json:"progress_summary"`
	Blocker           string `json:"blocker"`
	ProgressTruncated bool   `json:"progress_truncated"`
	BlockerTruncated  bool   `json:"blocker_truncated"`
}

type createRequest struct {
	Title    string `json:"title"`
	Brief    string `json:"brief"`
	WorkerID string `json:"worker_id"`
	Status   string `json:"status"`
}

type whatChangedPatch struct {
	Title            *string `json:"title"`
	Body             *string `json:"body"`
	ExpectedRevision *int64  `json:"expected_revision,omitempty"`
}

// Omission preserves the historic request fingerprint for exact receipt
// recovery. Explicit null is not a revision or a legacy omitted field.
func (p *whatChangedPatch) UnmarshalJSON(data []byte) error {
	type plain whatChangedPatch
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if strings.TrimSpace(string(fields["expected_revision"])) == "null" {
		return errors.New("null expected summary revision")
	}
	return strictjson.Decode(data, (*plain)(p))
}

type editRequest struct {
	WhatChanged      *whatChangedPatch `json:"what_changed,omitempty"`
	ExpectedRevision int64             `json:"expected_revision"`
	Progress         *progressPatch    `json:"progress,omitempty"`
	Title            *string           `json:"title"`
	Brief            *string           `json:"brief"`
	WorkerID         *string           `json:"worker_id"`
	Status           *string           `json:"status"`
	BlockedBy        *[]string         `json:"blocked_by,omitempty"`
	AddBlocker       *typedWaitInput   `json:"add_blocker,omitempty"`
	ClearBlocker     *typedWaitClear   `json:"clear_blocker,omitempty"`
}

type receipt struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Outcome  string `json:"outcome"`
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

// A job owner is an exact retained recipient, not a replay selector.
// Require the compact notice to fit without truncating that identity.
func validateNewJobOwner(previous, next string) error {
	if next != previous && !validRetainedJobOwner(next) {
		return core.Fail("validation_failed", "This worker ID does not fit the job assignment notice.", 400)
	}
	return nil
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
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{
			Operation: "jobs.create", Target: "jobs", Key: key, Request: req,
		}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if err := validateNewJobOwner("", req.WorkerID); err != nil {
				return nil, err
			}
			if req.WorkerID != "" {
				if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, req.WorkerID); err != nil {
					return nil, err
				}
			}
			now := timestamp()
			created := job{ID: core.NewID("job"), ProjectID: scope.ProjectID, Title: req.Title,
				Brief: req.Brief, WorkerID: req.WorkerID, Status: req.Status, Revision: 1,
				CreatedAt: now, UpdatedAt: now}
			if _, err := tx.ExecContext(ctx, `INSERT INTO jobs
				(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at)
				VALUES(?,?,?,?,NULLIF(?,''),?,1,?,?)`, created.ProjectID, created.ID, created.Title,
				created.Brief, created.WorkerID, created.Status, now, now); err != nil {
				return nil, err
			}
			if err := seedEmptyProgress(ctx, tx, created); err != nil {
				return nil, err
			}
			if err := appendHistory(ctx, tx, scope, created); err != nil {
				return nil, err
			}
			if err := core.AppendEvent(ctx, tx, scope, "job.created", created.ID, 1,
				map[string]string{"status": created.Status, "worker_id": created.WorkerID}); err != nil {
				return nil, err
			}
			if err := appendAssignmentEvents(ctx, tx, scope, "", created); err != nil {
				return nil, err
			}
			if err := appendReadyEvent(ctx, tx, scope, "", "", created); err != nil {
				return nil, err
			}
			return receipt{ID: created.ID, Revision: 1, Outcome: "created"}, nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusCreated, json.RawMessage(result))
	}
}

func jobsListSource(workerID, status string) string {
	if workerID != "" && status != "" {
		return "jobs INDEXED BY " + workerStatusIndexName
	}
	return "jobs"
}

func jobsListQuery(projectID, workerID, status, after string, limit int) (string, []any, error) {
	query := ""
	var args []any
	if status == "open" {
		afterStatus, afterID := "", ""
		if after != "" {
			var position []string
			if json.Unmarshal([]byte(after), &position) != nil || len(position) != 2 || !validStatuses[position[0]] || position[0] == "completed" || position[1] == "" || len(position[1]) > 128 || !utf8.ValidString(position[1]) || strings.TrimSpace(position[1]) != position[1] || strings.IndexFunc(position[1], unicode.IsControl) >= 0 {
				return "", nil, core.Fail("invalid_cursor", "Use a valid cursor from this open job list.", http.StatusBadRequest)
			}
			afterStatus, afterID = position[0], position[1]
		}
		var branches []string
		for _, selectedStatus := range []string{"active", "blocked", "parked"} {
			if selectedStatus < afterStatus {
				continue
			}
			branch := `SELECT id,title,COALESCE(worker_id,'') AS worker_id,status,revision,project_id FROM ` + jobsListSource(workerID, selectedStatus) + ` WHERE project_id=? AND status=?`
			args = append(args, projectID, selectedStatus)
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
		query = `SELECT * FROM (` + strings.Join(branches, ` UNION ALL `) + `) ORDER BY status,id LIMIT ?`
		args = append(args, limit+1)
	} else {
		query = `SELECT id,title,COALESCE(worker_id,'') AS worker_id,status,revision,project_id FROM ` + jobsListSource(workerID, status) + ` WHERE project_id=? AND id>?`
		args = []any{projectID, after}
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
	query = `WITH selected AS (` + query + `) SELECT s.id,s.title,s.worker_id,s.status,s.revision,CASE WHEN typeof(p.summary)='text' AND octet_length(p.summary)<=8192*octet_length('a') THEN p.summary END,CASE WHEN typeof(p.blocker)='text' AND octet_length(p.blocker)<=4096*octet_length('a') THEN p.blocker END,p.job_revision FROM selected s LEFT JOIN job_progress p ON p.project_id=s.project_id AND p.job_id=s.id`
	if status == "open" {
		query += ` ORDER BY s.status,s.id`
	} else {
		query += ` ORDER BY s.id`
	}
	return query, args, nil
}

// Keep continuation tokens bounded even when listing a retained long worker ID.
func jobListCursorKey(projectID, workerID, status string) string {
	filter, _ := json.Marshal([]string{projectID, workerID, status})
	return fmt.Sprintf("jobs-list-v2:%x", sha256.Sum256(filter))
}

// A retained project can be selected by a short handle while its stored ID is
// much larger. Scope compaction is local to Jobs reads; it signs a digest of
// the exact resolved ID and does not alter authorization or SQL selectors.
func boundedJobsCursorScope(scope core.Scope) core.Scope {
	if len(scope.ProjectID) > 128 {
		scope.ProjectID = fmt.Sprintf("jobs-project-sha256:%x", sha256.Sum256([]byte(scope.ProjectID)))
	}
	return scope
}

func listJobs(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "invalid_query", "limit", "cursor", "worker_id", "status"); err != nil {
			core.WriteError(w, err)
			return
		}
		limit, err := core.PageLimit(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		workerID := r.URL.Query().Get("worker_id")
		status := r.URL.Query().Get("status")
		if status != "open" {
			workerID = strings.TrimSpace(workerID)
		} else if !validRetainedJobOwner(workerID) {
			core.WriteError(w, core.Fail("invalid_filter", "Use a valid retained worker filter.", http.StatusBadRequest))
			return
		}
		if status != "" && status != "open" && !validStatuses[status] {
			core.WriteError(w, core.Fail("invalid_status", "status is not supported", http.StatusBadRequest))
			return
		}
		filterKey := jobListCursorKey(scope.ProjectID, workerID, status)
		// Existing ID-ordered filters accept their pre-digest continuation for the
		// same instance, caller, project and filter. The open union has no legacy key.
		legacy, _ := json.Marshal([]string{scope.ProjectID, workerID, status})
		cursorScope := boundedJobsCursorScope(scope)
		token := r.URL.Query().Get("cursor")
		matches := func(candidate string) bool {
			return candidate == filterKey || (status != "open" && candidate == string(legacy))
		}
		_, after, err := store.ParseCursorMatching(cursorScope, token, matches)
		if err != nil && cursorScope.ProjectID != scope.ProjectID {
			_, after, err = store.ParseCursorMatching(scope, token, matches)
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		query, args, err := jobsListQuery(scope.ProjectID, workerID, status, after, limit)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		rows, err := store.DB().QueryContext(r.Context(), query, args...)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		defer rows.Close()
		result := page{Items: make([]compactJob, 0, limit)}
		lastID, lastStatus := "", ""
		for rows.Next() {
			if len(result.Items) == limit {
				result.HasMore = true
				break
			}
			var item compactJob
			var summary, blocker sql.NullString
			var progressRevision sql.NullInt64
			if err := rows.Scan(&item.ID, &item.Title, &item.WorkerID, &item.Status, &item.Revision, &summary, &blocker, &progressRevision); err != nil {
				core.WriteError(w, err)
				return
			}
			if !summary.Valid || !blocker.Valid || !progressRevision.Valid || progressRevision.Int64 < 1 || progressRevision.Int64 > item.Revision || !validCheckpointText(summary.String, 8<<10, false) || !validCheckpointText(blocker.String, 4<<10, false) {
				core.WriteError(w, progressUnavailable())
				return
			}
			item.ProgressSummary, item.ProgressTruncated = deliveryPreview(summary.String)
			item.Blocker, item.BlockerTruncated = deliveryPreview(blocker.String)
			lastID, lastStatus = item.ID, item.Status
			result.Items = append(result.Items, item)
		}
		if err := rows.Err(); err != nil {
			core.WriteError(w, err)
			return
		}
		if result.HasMore && lastID != "" {
			after := lastID
			if status == "open" {
				position, _ := json.Marshal([]string{lastStatus, lastID})
				after = string(position)
			}
			result.Cursor = store.Cursor(cursorScope, filterKey, after)
		}
		core.WriteJSON(w, http.StatusOK, result)
	}
}

func getJob(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		params, err := core.QueryKeys(r, "invalid_query", "include_blockers")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var item currentJob
		var blockers []jobblocker.Entry
		_, include := params["include_blockers"]
		if include && params.Get("include_blockers") != "true" {
			core.WriteError(w, core.Fail("invalid_query", "Use include_blockers=true.", http.StatusBadRequest))
			return
		}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			item, err = readCurrentJob(ctx, tx, store, scope, r.PathValue("job_id"))
			if err != nil || !include {
				return err
			}
			blockers, err = readTypedWaits(ctx, tx, scope.ProjectID, item.ID)
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if include {
			writeProgressJSON(w, struct {
				currentJob
				Blockers []jobblocker.Entry `json:"blockers"`
			}{item, blockers}, min(currentJobResponseLimit(scope.ProjectID)+768<<10, maxProgressHistory))
			return
		}
		writeProgressJSON(w, item, currentJobResponseLimit(scope.ProjectID))
	}
}

func editJob(store *core.Store, projection func(context.Context, *sql.Tx, string, []string) error) http.HandlerFunc {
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
			// Existing receipts replay before this callback, including historical empty patches.
			if p := req.Progress; p != nil && p.Summary == nil && p.Next == nil && p.Blocker == nil && p.Evidence == nil {
				return nil, core.Fail("empty_edit", "progress must include at least one editable field", http.StatusBadRequest)
			}
			current, err := readJob(ctx, tx, scope.ProjectID, jobID)
			if err != nil {
				return nil, err
			}
			if current.Revision != req.ExpectedRevision {
				return nil, revisionConflict(current.Revision)
			}
			var previousSummary Summary
			noteChanged := false
			if change := req.WhatChanged; change != nil {
				// The independent summary guard is opt-in for compatibility:
				// omission retains legacy last-write-wins summary replacement,
				// while the job revision guard always applies.
				previousSummary, err = ReadSummary(ctx, tx, scope.ProjectID, jobID)
				if err != nil {
					return nil, err
				}
				if change.ExpectedRevision != nil && previousSummary.Revision != *change.ExpectedRevision {
					return nil, &core.Error{Code: "summary_revision_conflict", Message: "Reload the current summary before replacing it.", Status: 409, Details: map[string]any{"current_revision": previousSummary.Revision}}
				}
				noteChanged = previousSummary.Title != *change.Title || previousSummary.Body != *change.Body
			}
			previousProgress, _, err := readProgress(ctx, tx, scope.ProjectID, jobID, current.Revision)
			if err != nil {
				return nil, err
			}
			nextProgress := applyProgressPatch(previousProgress, req.Progress)
			if !validProgress(nextProgress) {
				return nil, core.Fail("validation_failed", "Progress exceeds its content limits.", 400)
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
				if err := validateNewJobOwner(current.WorkerID, next.WorkerID); err != nil {
					return nil, err
				}
			}
			if req.Status != nil {
				next.Status = *req.Status
			}
			blockersChanged := false
			var blockers []string
			if req.BlockedBy != nil {
				if blockers, err = normalizeBlockers(ctx, tx, scope.ProjectID, jobID, *req.BlockedBy); err != nil {
					return nil, err
				}
				existing, err := readBlockers(ctx, tx, scope.ProjectID, jobID)
				if err != nil {
					return nil, err
				}
				// Normalize only the comparison: SQLite's text order can
				// differ from Go's on UTF-16 stores. Read order is unchanged.
				slices.Sort(existing)
				blockersChanged = !slices.Equal(existing, blockers)
				if blockersChanged {
					if err := replaceBlockers(ctx, tx, scope.ProjectID, jobID, blockers); err != nil {
						return nil, err
					}
				}
			}
			typedChanged, err := editTypedWait(ctx, tx, scope, current, req)
			if err != nil {
				return nil, err
			}
			blockersChanged = blockersChanged || typedChanged
			// An active job with an open blocker is shown as blocked. Clearing the last typed wait resumes a blocked job, not a parked one.
			if next.Status == "active" || (req.ClearBlocker != nil && req.Status == nil && next.Status == "blocked") {
				open, err := openBlockers(ctx, tx, scope.ProjectID, jobID)
				if err != nil {
					return nil, err
				}
				if open > 0 {
					next.Status = "blocked"
				} else if req.ClearBlocker != nil && req.Status == nil && next.Status == "blocked" {
					next.Status = "active"
				}
			}
			if next.WorkerID != "" {
				checkWorker := core.CheckWorker
				if next.WorkerID != current.WorkerID || next.Status != "completed" {
					checkWorker = core.CheckActiveWorker
				}
				if err := checkWorker(ctx, tx, scope.ProjectID, next.WorkerID); err != nil {
					return nil, err
				}
			}
			if next == current && !blockersChanged && !noteChanged && reflect.DeepEqual(previousProgress, nextProgress) {
				return receipt{ID: current.ID, Revision: current.Revision, Outcome: "unchanged"}, nil
			}
			if current.Revision == math.MaxInt64 {
				return nil, revisionConflict(current.Revision)
			}
			if err := clearReassignedPrimary(ctx, tx, scope, current, next); err != nil {
				return nil, err
			}
			next.Revision++
			next.UpdatedAt = timestamp()
			res, err := tx.ExecContext(ctx, `UPDATE jobs SET title=?,brief=?,worker_id=NULLIF(?,''),status=?,revision=?,updated_at=?
				WHERE project_id=? AND id=? AND revision=?`, next.Title, next.Brief, next.WorkerID, next.Status,
				next.Revision, next.UpdatedAt, scope.ProjectID, jobID, current.Revision)
			if err != nil {
				return nil, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return nil, err
			}
			if n != 1 {
				latest, err := readJob(ctx, tx, scope.ProjectID, jobID)
				if err != nil {
					return nil, err
				}
				return nil, revisionConflict(latest.Revision)
			}
			if !reflect.DeepEqual(previousProgress, nextProgress) {
				if err := storeProgress(ctx, tx, next, nextProgress, core.NewID("job_progress"), scope.PrincipalID, scope.WorkerID, next.UpdatedAt); err != nil {
					return nil, err
				}
			}
			if noteChanged {
				if _, err := writeAuthoredSummary(ctx, tx, scope, previousSummary, next.Revision, *req.WhatChanged.Title, *req.WhatChanged.Body, next.UpdatedAt); err != nil {
					return nil, err
				}
			}
			if err := appendHistory(ctx, tx, scope, next); err != nil {
				return nil, err
			}
			if err := appendTypedWaitResolution(ctx, tx, scope, next, req.ClearBlocker); err != nil {
				return nil, err
			}
			if err := appendJobUpdatedEvent(ctx, tx, scope, next, ""); err != nil {
				return nil, err
			}
			if err := appendAssignmentEvents(ctx, tx, scope, current.WorkerID, next); err != nil {
				return nil, err
			}
			if err := appendReadyEvent(ctx, tx, scope, current.WorkerID, current.Status, next); err != nil {
				return nil, err
			}
			var changedJobs []string
			var recordChange func(string)
			if projection != nil {
				recordChange = func(id string) { changedJobs = append(changedJobs, id) }
				if current.WorkerID != next.WorkerID || current.Status != next.Status {
					recordChange(jobID)
				}
			}
			if current.Status != "completed" && next.Status == "completed" {
				if err := releaseDependents(ctx, tx, scope, next.ID, recordChange); err != nil {
					return nil, err
				}
			} else if current.Status == "completed" && next.Status != "completed" {
				if err := reblockDependents(ctx, tx, scope, next.ID, recordChange); err != nil {
					return nil, err
				}
			}
			// Refresh once, after all authoritative status and assignment
			// changes, so public history cannot retain an intermediate state.
			if len(changedJobs) != 0 {
				if err := projection(ctx, tx, scope.ProjectID, changedJobs); err != nil {
					return nil, err
				}
			}
			return receipt{ID: next.ID, Revision: next.Revision, Outcome: "updated"}, nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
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
		legacy := "job-history:" + scope.ProjectID + ":" + jobID
		filter := legacy
		cursorScope := boundedJobsCursorScope(scope)
		if cursorScope.ProjectID != scope.ProjectID {
			filter = "job-history-compact:" + jobID
		}
		token := r.URL.Query().Get("cursor")
		after, err := store.ParseCursor(cursorScope, filter, token)
		if err != nil && cursorScope.ProjectID != scope.ProjectID {
			after, err = store.ParseCursor(scope, legacy, token)
		}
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
		query := `SELECT revision,actor_id,` + boundedHistoryReadState + `,created_at FROM job_history h WHERE project_id=? AND job_id=? AND revision>? ORDER BY revision LIMIT ?`
		rows, err := store.DB().QueryContext(r.Context(), query, maxProgressHistory, maxJobContext, scope.ProjectID, jobID, afterRevision, limit+1)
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
			var published bool
			item, published = presentStoredJobHistory(item, scope.ProjectID, jobID)
			if !state.Valid || !published {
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
			envelope, err := json.Marshal(historyPage{Items: []historyEntry{}, HasMore: true, Cursor: store.Cursor(cursorScope, filter, fmt.Sprint(item.Revision))})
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
			result.Cursor = store.Cursor(cursorScope, filter, fmt.Sprint(last))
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
	state, err := json.Marshal(struct {
		job
		Progress progress `json:"progress"`
	}{item, p})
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
	if err := validateTypedWaitEdit(req); err != nil {
		return err
	}
	if req.ExpectedRevision < 1 {
		return core.Fail("invalid_revision", "expected_revision must be at least 1", http.StatusBadRequest)
	}
	if req.Title == nil && req.Brief == nil && req.WorkerID == nil && req.Status == nil && req.Progress == nil && req.BlockedBy == nil && req.AddBlocker == nil && req.ClearBlocker == nil && req.WhatChanged == nil {
		return core.Fail("empty_edit", "at least one editable field is required", http.StatusBadRequest)
	}
	if change := req.WhatChanged; change != nil && (change.Title == nil || change.Body == nil || !validSummary(*change.Title, *change.Body) || change.ExpectedRevision != nil && (*change.ExpectedRevision < 0 || *change.ExpectedRevision == math.MaxInt64)) {
		return core.Fail("validation_failed", "Supply both an explicit title up to 240 bytes and body up to 2000 bytes, or both empty to clear.", 400)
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
}

func timestamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }
