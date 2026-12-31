package jobs

import (
	"context"
	"database/sql"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const workerConsoleLimit = 12

type workerConsoleJob struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	Status           string `json:"status"`
	Blocker          string `json:"blocker"`
	BlockerTruncated bool   `json:"blocker_truncated"`
}

type workerConsoleActivity struct {
	Kind       string `json:"kind"`
	Revision   int64  `json:"revision"`
	RecordedAt string `json:"recorded_at"`
}

type workerConsole struct {
	ProjectID       string                  `json:"project_id"`
	WorkerID        string                  `json:"worker_id"`
	PrimaryJobID    string                  `json:"primary_job_id"`
	Paused          bool                    `json:"paused"`
	Jobs            []workerConsoleJob      `json:"jobs"`
	JobsHaveMore    bool                    `json:"jobs_have_more"`
	Activity        []workerConsoleActivity `json:"activity"`
	ActivityHasMore bool                    `json:"activity_has_more"`
}

func workerDeliveryConsole(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err = core.QueryKeys(r, "invalid_query"); err != nil {
			core.WriteError(w, err)
			return
		}
		worker := r.PathValue("worker_id")
		if !validPrimaryID(worker) {
			core.WriteError(w, core.Fail("validation_failed", "Select a valid worker identity.", 400))
			return
		}
		result := workerConsole{
			ProjectID: scope.ProjectID, WorkerID: worker,
			Jobs: make([]workerConsoleJob, 0, workerConsoleLimit), Activity: make([]workerConsoleActivity, 0, workerConsoleLimit),
		}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if err := activePrimaryWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return err
			}
			focus, err := readPrimaryJob(ctx, tx, scope.ProjectID, worker)
			if err != nil {
				return err
			}
			pause, err := readWorkerPause(ctx, tx, scope.ProjectID, worker)
			if err != nil {
				return err
			}
			result.PrimaryJobID, result.Paused = focus.JobID, pause.Paused
			if err := workerConsoleJobs(ctx, tx, &result); err != nil {
				return err
			}
			return workerConsoleActivityRead(ctx, tx, &result)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, result)
	}
}

func workerConsoleJobs(ctx context.Context, tx *sql.Tx, out *workerConsole) error {
	// Bound the worker/status-indexed candidate read before touching progress.
	rows, err := tx.QueryContext(ctx, `WITH blocked AS MATERIALIZED (
 SELECT id,title,status,revision,project_id,0 AS priority FROM jobs
 WHERE project_id=? AND worker_id=? AND status='blocked' ORDER BY id LIMIT ?
 ), active AS MATERIALIZED (
 SELECT id,title,status,revision,project_id,1 AS priority FROM jobs
 WHERE project_id=? AND worker_id=? AND status='active' ORDER BY id LIMIT ?
 ), parked AS MATERIALIZED (
 SELECT id,title,status,revision,project_id,2 AS priority FROM jobs
 WHERE project_id=? AND worker_id=? AND status='parked' ORDER BY id LIMIT ?
 ), selected AS MATERIALIZED (
 SELECT * FROM blocked UNION ALL SELECT * FROM active UNION ALL SELECT * FROM parked
 ORDER BY priority,id LIMIT ?
 )
 SELECT j.id,j.title,j.status,j.revision,
 CASE WHEN typeof(p.summary)='text' AND octet_length(p.summary)<=8192*octet_length('a') THEN p.summary END,
 CASE WHEN typeof(p.blocker)='text' AND octet_length(p.blocker)<=4096*octet_length('a') THEN p.blocker END,
 p.job_revision FROM selected j
 LEFT JOIN job_progress p ON p.project_id=j.project_id AND p.job_id=j.id
 ORDER BY j.priority,j.id`, out.ProjectID, out.WorkerID, workerConsoleLimit+1, out.ProjectID, out.WorkerID, workerConsoleLimit+1,
		out.ProjectID, out.WorkerID, workerConsoleLimit+1, workerConsoleLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Jobs) == workerConsoleLimit {
			out.JobsHaveMore = true
			break
		}
		var job workerConsoleJob
		var revision int64
		var summary, blocker sql.NullString
		var progressRevision sql.NullInt64
		if err := rows.Scan(&job.ID, &job.Title, &job.Status, &revision, &summary, &blocker, &progressRevision); err != nil {
			return err
		}
		if !validPrimaryID(job.ID) || strings.TrimSpace(job.Title) == "" || len(job.Title) > 4096 || !utf8.ValidString(job.Title) {
			return core.Fail("storage_unavailable", "Stored worker delivery state is unavailable.", 500)
		}
		// A title-only edit advances the job, not its last recorded progress.
		if !summary.Valid || !blocker.Valid || !progressRevision.Valid ||
			progressRevision.Int64 < 1 || progressRevision.Int64 > revision ||
			!validCheckpointText(summary.String, 8<<10, false) || !validCheckpointText(blocker.String, 4<<10, false) {
			return progressUnavailable()
		}
		job.Blocker, job.BlockerTruncated = deliveryPreview(blocker.String)
		out.Jobs = append(out.Jobs, job)
	}
	return rows.Err()
}

func workerConsoleActivityRead(ctx context.Context, tx *sql.Tx, out *workerConsole) error {
	// Keep the indexed recent-revision suffix of each stream. Merge those
	// bounded samples by actual time before applying the shared display limit.
	rows, err := tx.QueryContext(ctx, `WITH focus AS MATERIALIZED (
 SELECT CASE reason WHEN 'selected' THEN 'focus_selected' WHEN 'cleared' THEN 'focus_cleared' WHEN 'job_reassigned' THEN 'focus_reassigned' ELSE '' END AS kind,revision,created_at
 FROM worker_primary_job_history WHERE project_id=? AND worker_id=? ORDER BY revision DESC LIMIT ?
 ), pause AS MATERIALIZED (
 SELECT CASE paused WHEN 1 THEN 'paused' WHEN 0 THEN 'resumed' ELSE '' END AS kind,revision,created_at
 FROM worker_pause_history WHERE project_id=? AND worker_id=? ORDER BY revision DESC LIMIT ?
 )
 SELECT kind,revision,created_at FROM focus
 UNION ALL SELECT kind,revision,created_at FROM pause`, out.ProjectID, out.WorkerID, workerConsoleLimit+1, out.ProjectID, out.WorkerID, workerConsoleLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	type timedActivity struct {
		item workerConsoleActivity
		at   time.Time
	}
	candidates := make([]timedActivity, 0, 2*(workerConsoleLimit+1))
	for rows.Next() {
		var item workerConsoleActivity
		if err := rows.Scan(&item.Kind, &item.Revision, &item.RecordedAt); err != nil {
			return err
		}
		at, err := time.Parse(time.RFC3339Nano, item.RecordedAt)
		if err != nil || item.Kind == "" || item.Revision < 1 {
			return core.Fail("storage_unavailable", "Stored worker delivery activity is unavailable.", 500)
		}
		candidates = append(candidates, timedActivity{item, at})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if !a.at.Equal(b.at) {
			return a.at.After(b.at)
		}
		if a.item.Kind != b.item.Kind {
			return a.item.Kind < b.item.Kind
		}
		return a.item.Revision > b.item.Revision
	})
	out.ActivityHasMore = len(candidates) > workerConsoleLimit
	for _, candidate := range candidates[:min(len(candidates), workerConsoleLimit)] {
		out.Activity = append(out.Activity, candidate.item)
	}
	return nil
}
