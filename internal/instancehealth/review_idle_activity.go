package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// readReviewIdleOwnerAssignment proves the notice owner and returns when the
// review queue role was assigned to it, if it holds that role. A newly
// assigned owner gets a fresh hour. Nothing else the owner does moves the
// clock: following, routing, replying or requesting reviews leaves the work
// outstanding. A muted row cannot establish inactivity. A project coordinator
// without a retained active following is not a proven PR owner for this use.
func readReviewIdleOwnerAssignment(ctx context.Context, tx *sql.Tx, project string, pull int64, owner string) (assignedAt time.Time, known bool, err error) {
	if project == "" || owner == "" || pull <= 0 {
		return assignedAt, false, nil
	}
	queueOwner, err := inbox.RoleHolder(ctx, tx, project, inbox.RoleReviewQueueOwner)
	if err != nil {
		return assignedAt, false, err
	}
	queueOverride := queueOwner == owner
	if queueOwner != "" && !queueOverride {
		return assignedAt, false, nil
	}
	if queueOverride {
		var assigned string
		err := tx.QueryRowContext(ctx, `SELECT updated_at FROM project_roles WHERE project_id=? AND role=? AND worker_id=?`, project, inbox.RoleReviewQueueOwner, owner).Scan(&assigned)
		if errors.Is(err, sql.ErrNoRows) {
			return assignedAt, false, nil
		}
		if err != nil {
			return assignedAt, false, err
		}
		if assignedAt = parse(assigned); assignedAt.IsZero() {
			return assignedAt, false, nil
		}
	}
	var mode, touched string
	err = tx.QueryRowContext(ctx, `SELECT f.mode,f.updated_at FROM review_pr_followers f
 JOIN workers w ON w.project_id=f.project_id AND w.id=f.worker_id
 WHERE f.project_id=? AND f.pull_number=? AND f.worker_id=?
 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)`, project, pull, owner).Scan(&mode, &touched)
	if errors.Is(err, sql.ErrNoRows) {
		// The exact role assignment proves ownership even before its
		// holder follows this PR.
		return assignedAt, queueOverride, nil
	}
	if err != nil {
		return assignedAt, false, err
	}
	if mode != "auto" && mode != "follow" {
		return assignedAt, false, nil
	}
	return assignedAt, !parse(touched).IsZero(), nil
}
