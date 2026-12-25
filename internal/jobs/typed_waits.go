package jobs

import (
	"context"
	"database/sql"
	"net/http"
	"regexp"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

func invalidTypedWait(message string) error {
	return core.Fail("invalid_job_blocker", message, http.StatusBadRequest)
}

// Keep nested fields as strict as the surrounding job edit. For a typed wait,
// an explicit null is malformed, not equivalent to an omitted target.
type typedWaitInput jobblocker.Input

func (v *typedWaitInput) UnmarshalJSON(raw []byte) error {
	type wire typedWaitInput
	var out wire
	if err := rejectNullFields(raw, &out); err != nil {
		return err
	}
	*v = typedWaitInput(out)
	return nil
}

type typedWaitClear jobblocker.Clear

func (v *typedWaitClear) UnmarshalJSON(raw []byte) error {
	type wire typedWaitClear
	var out wire
	if err := rejectNullFields(raw, &out); err != nil {
		return err
	}
	*v = typedWaitClear(out)
	return nil
}

func editTypedWait(ctx context.Context, tx *sql.Tx, scope core.Scope, current job, req editRequest) (bool, error) {
	if req.AddBlocker == nil && req.ClearBlocker == nil {
		return false, nil
	}
	completed := current.Status == "completed"
	if completed {
		if req.ClearBlocker == nil {
			return false, invalidTypedWait("Reopen the job before editing its waits.")
		}
		if req.Status != nil {
			return false, invalidTypedWait("Omit status to clear a retained person or text wait without reopening the completed job.")
		}
	}
	if c := req.ClearBlocker; c != nil {
		// Resolving a retained human wait on a completed job is historical
		// cleanup, not a reopen. Do not extend this to dependency/CI waits.
		result, err := tx.ExecContext(ctx, `DELETE FROM job_typed_blockers
 WHERE project_id=? AND job_id=? AND id=? AND (NOT ? OR kind IN ('person','text'))`,
			scope.ProjectID, current.ID, c.ID, completed)
		if err != nil {
			return false, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		if count != 1 {
			if completed {
				return false, invalidTypedWait("Select a retained person or text wait on this completed job.")
			}
			return false, invalidTypedWait("The selected wait no longer belongs to this job.")
		}
		return true, nil
	}
	input := jobblocker.Input(*req.AddBlocker)
	if input.Kind == jobblocker.Job {
		if _, err := normalizeBlockers(ctx, tx, scope.ProjectID, current.ID, []string{input.JobID}); err != nil {
			return false, err
		}
		prerequisite, err := readJob(ctx, tx, scope.ProjectID, input.JobID)
		if err != nil {
			return false, err
		}
		if prerequisite.Status == "completed" {
			return false, invalidTypedWait("The prerequisite job is already completed.")
		}
	}
	if input.Kind == jobblocker.Person {
		if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, input.WorkerID); err != nil {
			return false, err
		}
	}
	var count int
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(MAX(kind=? AND target_job=? AND target_worker=? AND detail=? AND target_pull=0 AND target_repository=0),0) FROM job_typed_blockers WHERE project_id=? AND job_id=?`,
		input.Kind, input.JobID, input.WorkerID, input.Text, scope.ProjectID, current.ID).Scan(&count, &duplicate); err != nil {
		return false, err
	}
	if duplicate {
		return false, nil
	}
	if count >= jobblocker.MaxEntries {
		return false, invalidTypedWait("This job already has the maximum number of waits.")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO job_typed_blockers(project_id,job_id,id,kind,target_job,target_worker,detail) VALUES (?,?,?,?,?,?,?)`,
		scope.ProjectID, current.ID, core.NewID("blocker"), input.Kind, input.JobID, input.WorkerID, input.Text)
	return err == nil, err
}

func validateTypedWaitEdit(req editRequest) error {
	if req.AddBlocker != nil && req.ClearBlocker != nil || req.BlockedBy != nil && (req.AddBlocker != nil || req.ClearBlocker != nil) {
		return invalidTypedWait("Use one add_blocker, clear_blocker or blocked_by edit at a time.")
	}
	if req.Status != nil && *req.Status == "completed" && (req.AddBlocker != nil || req.ClearBlocker != nil) {
		return invalidTypedWait("Finish the wait edit before completing the job.")
	}
	if v := req.AddBlocker; v != nil {
		if !jobblocker.Input(*v).Valid() || v.Kind == jobblocker.CI || v.Kind == jobblocker.PRMerged {
			return invalidTypedWait("Use a valid job, person or text wait.")
		}
	}
	if v := req.ClearBlocker; v != nil && (!jobblocker.Clear(*v).Valid() || strings.TrimSpace(v.Reason) == "") {
		return invalidTypedWait("A wait ID and a nonblank resolution reason are required.")
	}
	return nil
}

// The live API publishes wait IDs in the browser's selector format. Keep
// stored target semantics, mutations and archival metadata independent.
var liveTypedWaitID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

func readTypedWaits(ctx context.Context, tx *sql.Tx, projectID, jobID string) ([]jobblocker.Entry, error) {
	rows, err := tx.QueryContext(ctx, `SELECT b.id,b.kind,b.target_job,b.target_pull,b.target_worker,b.detail
 FROM job_typed_blockers b LEFT JOIN jobs j ON j.project_id=b.project_id AND j.id=b.target_job
 WHERE b.project_id=? AND b.job_id=? AND (b.kind<>'job' OR j.status IS NOT 'completed')
 ORDER BY b.id LIMIT ?`, projectID, jobID, jobblocker.MaxReadableEntries+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]jobblocker.Entry, 0)
	for rows.Next() {
		var entry jobblocker.Entry
		if err := rows.Scan(&entry.ID, &entry.Kind, &entry.JobID, &entry.PullNumber, &entry.WorkerID, &entry.Text); err != nil {
			return nil, err
		}
		// Recover a mixed-version set by exposing all stable IDs, never a truncated set.
		if !entry.Valid() || !liveTypedWaitID.MatchString(entry.ID) || len(entries) >= jobblocker.MaxReadableEntries {
			return nil, contextUnavailable()
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func appendTypedWaitResolution(ctx context.Context, tx *sql.Tx, scope core.Scope, next job, clear *typedWaitClear) error {
	if clear == nil {
		return nil
	}
	// Keep history and public event projections unchanged. The exact typed
	// wait delete, new revision, audit event, and any v1 side row share the
	// existing authorized mutation transaction.
	return appendTypedWaitAuditV1(ctx, tx, scope, next, *clear)
}
