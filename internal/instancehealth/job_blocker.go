package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

const jobBlockedKind = "job_blocked"

// UpdateJobBlocker records or clears a job's owned condition in the job
// mutation's transaction. Repeated edits keep the original open condition.
func UpdateJobBlocker(ctx context.Context, tx *sql.Tx, scope core.Scope, job string, opening bool) error {
	subject := scope.ProjectID + "/" + job
	issue, err := readOpenIssue(ctx, tx, jobBlockedKind, subject)
	if err == nil {
		if opening {
			return nil
		}
		return resolve(ctx, tx, operators{}, issue, stamp(time.Now()), "cleared")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !opening {
		return nil
	}
	owner, err := jobBlockerOwner(ctx, tx, scope.ProjectID, job, scope.WorkerID)
	if err != nil || owner == "" {
		return err
	}
	return observe(ctx, tx, operators{}, time.Now(), observation{
		kind: jobBlockedKind, subject: subject, severity: "warning",
		detail:  fmt.Sprintf("Job %s needs help. Read its current blocker with job_read (CLI: fc jobs read %s).", job, job),
		project: scope.ProjectID, recipient: owner, excludedWorker: scope.WorkerID,
	})
}

func jobBlockerOwner(ctx context.Context, tx *sql.Tx, project, job, excluded string) (string, error) {
	var creator string
	err := tx.QueryRowContext(ctx, `SELECT w.id FROM events e
JOIN workers w ON w.project_id=e.project_id AND w.id=json_extract(e.payload_json,'$.creator_worker_id')
WHERE e.project_id=? AND e.resource_id=? AND e.event_type='job.created' AND e.revision=1 AND w.id<>?
AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)`,
		project, job, excluded).Scan(&creator)
	if !errors.Is(err, sql.ErrNoRows) {
		return creator, err
	}
	coordinator, err := inbox.RoleHolder(ctx, tx, project, inbox.RoleCoordinator)
	if coordinator == excluded {
		coordinator = ""
	}
	return coordinator, err
}

// A creator can retire or the coordinator can change after the open notice. Route
// the next reminder using current ownership without reopening the condition.
func refreshJobBlockerOwner(ctx context.Context, tx *sql.Tx, issue *Issue, at string) error {
	job := strings.TrimPrefix(issue.Subject, issue.ProjectID+"/")
	owner, err := jobBlockerOwner(ctx, tx, issue.ProjectID, job, issue.excludedWorker)
	if err != nil || issue.Recipient == owner {
		return err
	}
	if owner == "" {
		err = resolve(ctx, tx, operators{}, *issue, at, "no eligible recipient")
	} else {
		if err = inbox.SupersedeHealthAttention(ctx, tx, issue.ProjectID, issue.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET recipient=? WHERE id=?`, owner, issue.ID)
	}
	issue.Recipient = owner
	return err
}
