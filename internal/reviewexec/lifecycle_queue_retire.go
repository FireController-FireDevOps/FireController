package reviewexec

import (
	"context"
	"database/sql"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

// retireLifecycleQueued runs only after publishing through an authoritative
// comparison pin. It withdraws only queued intent; provider work is unchanged.
func (e *Engine) retireLifecycleQueued(ctx context.Context, tx *sql.Tx, project string, pull int64, state, observedAt string) ([]string, error) {
	// Open head movement is not withdrawal authority. The preparation
	// supervisor owns exact rediscovery and atomic rebinding of eligible
	// unused intent, including its retry floor and automatic selection.
	if state != "closed" && state != "merged" {
		return nil, nil
	}
	observed, err := time.Parse(time.RFC3339Nano, observedAt)
	if err != nil {
		return nil, err
	}
	reason := "target_closed"
	if state == "merged" {
		reason = "target_merged"
	}
	// SQLite's time conversion rounds away sub-millisecond precision.
	// Keep equal buckets in the prefilter and enforce the strict bound below.
	const batchLimit = 32
	rows, err := tx.QueryContext(ctx, `SELECT id,created_at FROM review_operations
 WHERE project_id=? AND pull_number=? AND state='queued' AND attempt_id='' AND julianday(created_at)<=julianday(?)
 ORDER BY id`, project, pull, observed.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	var ids []string
	for len(ids) < batchLimit && rows.Next() {
		var id, timestamp string
		if err = rows.Scan(&id, &timestamp); err != nil {
			break
		}
		if createdAt, parseErr := time.Parse(time.RFC3339Nano, timestamp); parseErr == nil && createdAt.Before(observed) {
			ids = append(ids, id)
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	return e.retireLifecycleCandidates(ctx, tx, project, ids, reason, readOperationWithWait)
}

func (e *Engine) retireLifecycleCandidates(ctx context.Context, tx *sql.Tx, project string, ids []string, reason string, read func(context.Context, EvidenceQuery, string, string) (Operation, error)) ([]string, error) {
	retired := make([]string, 0, len(ids))
	scope := core.Scope{ProjectID: project, PrincipalID: "service-lifecycle-sync"}
	for _, id := range ids {
		o, err := read(ctx, tx, project, id)
		if err != nil {
			// Decoding/read failures are classified before any cancellation.
			if e.skipUnavailableWait(ctx, o, err) || e.skipUnavailableOperation(ctx, o, err) {
				continue
			}
			return nil, err
		}
		// applyQueuedOperationControl checks the detached baseline before
		// its first write, so this typed refusal cannot leave partial edits.
		if _, err = e.applyQueuedOperationControl(ctx, tx, scope, o, "cancel", reason); err != nil {
			if e.skipUnavailableWait(ctx, o, err) {
				continue
			}
			return nil, err
		}
		retired = append(retired, id)
	}
	return retired, nil
}
