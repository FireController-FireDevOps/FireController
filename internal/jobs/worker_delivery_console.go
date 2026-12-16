package jobs

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/benhook1013/FireController/internal/core"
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
		scope, err := store.Scope(r, "read")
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
 SELECT j.id,j.title,j.status,COALESCE(p.blocker,'') FROM selected j
 LEFT JOIN job_progress p ON p.project_id=j.project_id AND p.job_id=j.id AND p.job_revision=j.revision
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
		if err := rows.Scan(&job.ID, &job.Title, &job.Status, &job.Blocker); err != nil {
			return err
		}
		if !validPrimaryID(job.ID) || strings.TrimSpace(job.Title) == "" || len(job.Title) > 4096 || !utf8.ValidString(job.Title) {
			return core.Fail("storage_unavailable", "Stored worker delivery state is unavailable.", 500)
		}
		if job.Status == "blocked" {
			job.Blocker, job.BlockerTruncated = deliveryPreview(job.Blocker)
		} else {
			job.Blocker = ""
		}
		out.Jobs = append(out.Jobs, job)
	}
	return rows.Err()
}

func workerConsoleActivityRead(ctx context.Context, tx *sql.Tx, out *workerConsole) error {
	// Native receipt streams are separately revision ordered. Merge only
	// their bounded suffixes; don't read actor, reasons, or payload columns.
	rows, err := tx.QueryContext(ctx, `WITH focus AS MATERIALIZED (
 SELECT CASE reason WHEN 'selected' THEN 'focus_selected' WHEN 'cleared' THEN 'focus_cleared' WHEN 'job_reassigned' THEN 'focus_reassigned' ELSE '' END AS kind,revision,created_at
 FROM worker_primary_job_history WHERE project_id=? AND worker_id=? ORDER BY revision DESC LIMIT ?
 ), pause AS MATERIALIZED (
 SELECT CASE paused WHEN 1 THEN 'paused' WHEN 0 THEN 'resumed' ELSE '' END AS kind,revision,created_at
 FROM worker_pause_history WHERE project_id=? AND worker_id=? ORDER BY revision DESC LIMIT ?
 )
 SELECT kind,revision,created_at FROM focus
 UNION ALL SELECT kind,revision,created_at FROM pause
 ORDER BY created_at DESC,kind,revision DESC LIMIT ?`, out.ProjectID, out.WorkerID, workerConsoleLimit+1, out.ProjectID, out.WorkerID, workerConsoleLimit+1, workerConsoleLimit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Activity) == workerConsoleLimit {
			out.ActivityHasMore = true
			break
		}
		var activity workerConsoleActivity
		if err := rows.Scan(&activity.Kind, &activity.Revision, &activity.RecordedAt); err != nil {
			return err
		}
		if _, err := time.Parse(time.RFC3339Nano, activity.RecordedAt); err != nil || activity.Kind == "" || activity.Revision < 1 {
			return core.Fail("storage_unavailable", "Stored worker delivery activity is unavailable.", 500)
		}
		out.Activity = append(out.Activity, activity)
	}
	return rows.Err()
}
