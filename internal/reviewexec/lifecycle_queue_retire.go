package reviewexec

import (
	"context"
	"database/sql"
	"math"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const lifecycleRetirePageSize = 32

// retireClosedTarget withdraws only never-admitted local work strictly older
// than the original terminal read. A full page advances even on refusals.
func (e *Engine) retireClosedTarget(ctx context.Context, tx *sql.Tx, project string, pull int64, state, readStarted, after string) ([]string, string, error) {
	reason := "target_closed"
	switch state {
	case "closed":
	case "merged":
		reason = "target_merged"
	default:
		return nil, "", nil
	}
	cutoff, exact := attemptRecordedTime(readStarted)
	if !exact {
		return nil, "", attemptTimingError()
	}
	// SQLite date conversion rounds sub-millisecond time; enforce the
	// strict nanosecond comparison on complete typed candidates below.
	rows, err := tx.QueryContext(ctx, `SELECT id FROM review_operations
 WHERE project_id=? AND pull_number=? AND state='queued' AND attempt_id='' AND typeof(id)='text'
 AND channel IN ('cli','hosted') AND id>? AND julianday(created_at)<=julianday(?) ORDER BY id LIMIT ?`,
		project, pull, after, readStarted, lifecycleRetirePageSize+1)
	if err != nil {
		return nil, "", err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, "", err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, "", err
	}
	if err := rows.Close(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(ids) > lifecycleRetirePageSize {
		ids = ids[:lifecycleRetirePageSize]
		next = ids[len(ids)-1]
	}
	var retired []string
	scope := core.Scope{ProjectID: project, PrincipalID: "service-lifecycle-sync"}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		if !identifier.MatchString(id) {
			continue
		}
		o, err := readOperationBase(ctx, tx, project, id)
		if err != nil {
			if isRetainedOperationDecodeError(err) || e.skipUnavailableWait(ctx, o, err) {
				continue
			}
			return nil, "", err
		}
		created, createdOK := attemptRecordedTime(o.CreatedAt)
		updated, updatedOK := attemptRecordedTime(o.UpdatedAt)
		if o.ID != id || o.ProjectID != project || o.PullNumber != pull || !validChannel(o.Channel) ||
			o.State != "queued" || o.AttemptID != "" || o.Revision <= 0 || o.Revision == math.MaxInt64 ||
			!createdOK || !updatedOK || updated.Before(created) || !created.Before(cutoff) || !updated.Before(cutoff) {
			continue
		}
		var admitted bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_execution_attempts WHERE operation_id=? AND project_id=?)`, id, project).Scan(&admitted); err != nil {
			return nil, "", err
		}
		if admitted {
			continue
		}
		// Any error after mutation begins must roll back the parent transaction.
		if _, err := e.applyQueuedOperationControl(ctx, tx, scope, o, "cancel", reason); err != nil {
			return nil, "", err
		}
		retired = append(retired, id)
	}
	return retired, next, ctx.Err()
}
