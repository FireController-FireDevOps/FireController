// Package joblog writes the dated entries of a job's history that no other
// table holds. See docs/job-history.md.
package joblog

import (
	"context"
	"database/sql"
)

const (
	DoneWhen     = "done_when"
	CheckNeeded  = "check_needed"
	CheckDropped = "check_dropped"
	Result       = "result"
	CheckMatches = "check_matches"
	CheckDiffers = "check_differs"
	Dropped      = "dropped"
	Approved     = "approved"
	Status       = "status"
	Assigned     = "assigned"
	WaitAdded    = "wait_added"
	WaitCleared  = "wait_cleared"
	// Quiet, Unreachable and NoAnswer are FireController's own: the assignee
	// was asked about a job that stands still, could not be reached, or did not
	// react.
	Quiet       = "quiet"
	Unreachable = "unreachable"
	NoAnswer    = "no_answer"

	// SameWorker is a check entry's detail when the worker that built the result
	// also checked it.
	SameWorker = "same_worker"
)

// keep is how many entries a job keeps, besides its original "Done when".
const keep = 500

type Entry struct{ Kind, Body, Detail string }

// Job names the job revision the entries belong to.
type Job struct {
	Project, ID string
	Revision    int64
}

// Append records entries by one worker. Actor is the credential or service.
func Append(ctx context.Context, tx *sql.Tx, job Job, actor, worker, at string, entries ...Entry) error {
	for _, entry := range entries {
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_log(project_id,job_id,job_revision,kind,actor_id,worker_id,body,detail,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			job.Project, job.ID, job.Revision, entry.Kind, actor, worker, entry.Body, entry.Detail, at); err != nil {
			return err
		}
	}
	if len(entries) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM job_log WHERE project_id=?1 AND job_id=?2
		AND sequence<=(SELECT sequence FROM job_log WHERE project_id=?1 AND job_id=?2 ORDER BY sequence DESC LIMIT 1 OFFSET ?3)
		AND sequence<>coalesce((SELECT min(sequence) FROM job_log WHERE project_id=?1 AND job_id=?2 AND kind=?4),0)`, job.Project, job.ID, keep, DoneWhen)
	return err
}
