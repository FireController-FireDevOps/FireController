package reviewexec

import (
	"context"
	"database/sql"
	"math"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// movedHeadMargin keeps a queued request created around the time of a PR read
// out of reach of that read: only a request clearly older than the read whose
// head it contradicts is retired.
const movedHeadMargin = 30 * time.Second

// retireMovedAutomatic cancels automatic review requests on a PR that are
// still queued and undispatched but name a head the PR no longer has. Each
// request stays pinned to its exact comparison (review-execution.md, "never
// silently follows a new head"); retiring it at once instead of when it
// reaches its turn lets the scheduler's next pass make a fresh request for
// the current head without losing the lane's slot. Explicit requests are
// never touched: they may carry approvals for their exact comparison and end
// as target_changed at preparation, as before.
func (e *Engine) retireMovedAutomatic(ctx context.Context, tx *sql.Tx, project string, pull int64, head, observedAt string) (int, error) {
	observed, err := time.Parse(time.RFC3339Nano, observedAt)
	if err != nil || !sha.MatchString(head) {
		return 0, nil
	}
	cutoff := observed.Add(-movedHeadMargin).UTC().Format(time.RFC3339Nano)
	rows, err := tx.QueryContext(ctx, `SELECT id FROM review_operations WHERE project_id=? AND pull_number=? AND state='queued' AND attempt_id='' AND head_sha<>? AND created_at<? ORDER BY id LIMIT 8`, project, pull, head, cutoff)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err = rows.Close(); err != nil {
		return 0, err
	}
	retired := 0
	for _, id := range ids {
		o, err := readOperationBase(ctx, tx, project, id)
		if err != nil {
			return retired, err
		}
		selection, err := automaticOperationSelection(ctx, tx, o)
		if err != nil {
			return retired, err
		}
		if selection == "" {
			continue
		}
		scope := core.Scope{ProjectID: project, PrincipalID: "service-lifecycle-sync"}
		if _, err = e.applyQueuedOperationControl(ctx, tx, scope, o, "cancel", ""); err != nil {
			return retired, err
		}
		retired++
	}
	stopped, err := e.retireMovedUnusedStops(ctx, tx, project, pull, head, cutoff)
	return retired + stopped, err
}

// retireMovedUnusedStops closes automatic requests on a PR's old head that
// were stopped before any provider contact on a hold that retries on its own
// (the Hosted chat gate or a transient source hold). Their retry only ever
// fires for the head they name, so once the PR moves they stayed held
// forever beside the request for the new head (FireMUD #3461, 12 Dec 2026).
// Each is returned to queued and cancelled as target_superseded, the same
// end a queued request on a moved head reaches.
func (e *Engine) retireMovedUnusedStops(ctx context.Context, tx *sql.Tx, project string, pull int64, head, cutoff string) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT o.id FROM review_operations o
		JOIN review_execution_attempts current ON current.id=o.attempt_id AND current.operation_id=o.id
		WHERE o.project_id=? AND o.pull_number=? AND o.head_sha<>? AND o.created_at<? AND o.state='held'
		AND (`+unusedRetrySQL("o", "o.reason")+` OR o.channel='hosted' AND o.reason='`+hostedChatGateHold+`')
		AND current.state='held' AND current.revision=2 AND current.anchor_json='null' AND current.intent='' AND current.external_id=''
		AND NOT EXISTS(SELECT 1 FROM review_cli_preflight p WHERE p.attempt_id=current.id)
		AND NOT EXISTS(SELECT 1 FROM review_hosted_preflight p WHERE p.attempt_id=current.id)
		AND NOT EXISTS(SELECT 1 FROM review_hosted_allowance_queries p WHERE p.attempt_id=current.id)
		AND NOT EXISTS(SELECT 1 FROM review_hosted_observations p WHERE p.attempt_id=current.id)
		ORDER BY o.id LIMIT 8`, project, pull, head, cutoff)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err = rows.Close(); err != nil {
		return 0, err
	}
	scope := core.Scope{ProjectID: project, PrincipalID: "service-lifecycle-sync"}
	retired := 0
	for _, id := range ids {
		o, err := readOperationBase(ctx, tx, project, id)
		if err != nil {
			return retired, err
		}
		selection, err := automaticOperationSelection(ctx, tx, o)
		if err != nil {
			return retired, err
		}
		if selection == "" || o.Revision == math.MaxInt64 {
			continue
		}
		at, err := attemptRecordingStamp(ctx, tx, o, nil, e.sampleExecutionTime())
		if err != nil {
			return retired, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE review_operations SET state='queued',reason='',attempt_id='',revision=revision+1,updated_at=? WHERE id=? AND revision=? AND state='held'`, at, o.ID, o.Revision); err != nil {
			return retired, err
		}
		if err = core.AppendEvent(ctx, tx, scope, "review.operation_updated", o.ID, o.Revision+1, map[string]string{"action": "retire_moved_head", "attempt_id": o.AttemptID}); err != nil {
			return retired, err
		}
		if o, err = readOperationBase(ctx, tx, project, id); err != nil {
			return retired, err
		}
		if _, err = e.applyQueuedOperationControl(ctx, tx, scope, o, "cancel", "target_superseded"); err != nil {
			return retired, err
		}
		retired++
	}
	return retired, nil
}

// retireClosedTarget cancels every queued, undispatched review request on a
// PR the provider reports merged or closed. Dispatch would end each one as
// target_merged/target_closed anyway (obsoleteTargetReason), but a request
// behind others is never rechecked, so it kept the PR's queue entry pending
// and blocked its removal. Started work is untouched; it settles normally.
func (e *Engine) retireClosedTarget(ctx context.Context, tx *sql.Tx, project string, pull int64, merged bool) (int, error) {
	reason := "target_closed"
	if merged {
		reason = "target_merged"
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM review_operations WHERE project_id=? AND pull_number=? AND state='queued' AND attempt_id='' ORDER BY id LIMIT 32`, project, pull)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err = rows.Close(); err != nil {
		return 0, err
	}
	scope := core.Scope{ProjectID: project, PrincipalID: "service-lifecycle-sync"}
	for i, id := range ids {
		o, err := readOperationBase(ctx, tx, project, id)
		if err != nil {
			return i, err
		}
		if _, err = e.applyQueuedOperationControl(ctx, tx, scope, o, "cancel", reason); err != nil {
			return i, err
		}
	}
	return len(ids), nil
}
