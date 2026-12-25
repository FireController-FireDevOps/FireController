package reviewexec

import (
	"context"
	"database/sql"
	"math"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const lifecycleRetirePageSize = 32

// retireLifecycleQueued runs only after publishing through an authoritative
// comparison pin. It withdraws only queued intent; provider work is unchanged.
func (e *Engine) retireLifecycleQueued(ctx context.Context, tx *sql.Tx, project string, pull int64, state, observedAt, after string) ([]string, string, error) {
	// Open head movement is not withdrawal authority. The preparation
	// supervisor owns exact rediscovery and atomic rebinding of eligible
	// unused intent, including its retry floor and automatic selection.
	if state != "closed" && state != "merged" {
		return nil, "", nil
	}
	observed, err := time.Parse(time.RFC3339Nano, observedAt)
	if err != nil {
		return nil, "", err
	}
	reason := "target_closed"
	if state == "merged" {
		reason = "target_merged"
	}
	// SQLite's time conversion rounds away sub-millisecond precision.
	// Keep equal buckets in the prefilter and enforce the strict bound below.
	// Only TEXT identities can be read back using the scoped TEXT-bound key.
	// Unsupported channels cannot supply a valid wait; leave those rows alone.
	rows, err := tx.QueryContext(ctx, `SELECT id,created_at FROM review_operations
 WHERE project_id=? AND pull_number=? AND state='queued' AND attempt_id='' AND typeof(id)='text' AND channel IN ('cli','hosted') AND id>? AND julianday(created_at)<=julianday(?)
 ORDER BY id LIMIT ?`, project, pull, after, observed.UTC().Format(time.RFC3339Nano), lifecycleRetirePageSize+1)
	if err != nil {
		return nil, "", err
	}
	var ids []string
	var last, next string
	for scanned := 0; rows.Next(); scanned++ {
		if scanned == lifecycleRetirePageSize {
			next = last
			break
		}
		var id, timestamp string
		if err = rows.Scan(&id, &timestamp); err != nil {
			break
		}
		// Advance even over refused candidates and fractional-time ties.
		last = id
		if createdAt, parseErr := time.Parse(time.RFC3339Nano, timestamp); parseErr == nil && createdAt.Before(observed) {
			ids = append(ids, id)
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, "", err
	}
	retired, err := e.retireLifecycleCandidates(ctx, tx, project, ids, reason, readOperationWithWait)
	if err != nil {
		return nil, "", err
	}
	return retired, next, nil
}

func (e *Engine) retireLifecycleCandidates(ctx context.Context, tx *sql.Tx, project string, ids []string, reason string, read func(context.Context, EvidenceQuery, string, string) (Operation, error)) ([]string, error) {
	retired := make([]string, 0, len(ids))
	scope := core.Scope{ProjectID: project, PrincipalID: "service-lifecycle-sync"}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		o, err := read(ctx, tx, project, id)
		if err != nil {
			// Decoding/read failures are classified before any cancellation.
			if e.skipUnavailableWait(ctx, o, waitDependencyError(err)) || e.skipUnavailableOperation(ctx, o, err) {
				continue
			}
			return nil, err
		}
		// A retained queued operation with no revision left cannot be
		// withdrawn. Do not roll back publication or other withdrawals.
		if o.Revision == math.MaxInt64 {
			continue
		}
		// applyQueuedOperationControl checks retained timing and the detached
		// baseline before its first write; those refusals are candidate-local.
		if _, err = e.applyQueuedOperationControl(ctx, tx, scope, o, "cancel", reason); err != nil {
			if e.skipUnavailableWait(ctx, o, err) || e.skipUnavailableOperation(ctx, o, err) {
				continue
			}
			return nil, err
		}
		retired = append(retired, id)
	}
	return retired, ctx.Err()
}
