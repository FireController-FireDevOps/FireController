package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ErrWorkspaceRecord protects one inconsistent checkout without stopping independent cleanup.
var ErrWorkspaceRecord = errors.New("inconsistent workspace retention record")

func workspaceRecordFailure() error {
	return errors.Join(ErrWorkspaceRecord, persistenceFailure())
}

func retentionWorkspaceRevision(value any) (int64, bool) {
	revision, ok := value.(int64)
	return revision, ok && revision > 0
}

// WorkspaceDisposable is an internal runtime read, not an agent permission.
// Terminal attempts cannot be restarted. Their immutable captures/evidence and
// journal remain retained separately; an account reservation always wins.
func (e *Engine) WorkspaceDisposable(ctx context.Context, capabilityID, attemptID string, now time.Time) (bool, error) {
	if e == nil || ctx == nil || !identifier.MatchString(attemptID) {
		return false, invalid()
	}
	capability, ok := e.capabilities[capabilityID]
	if !ok {
		return false, conflict()
	}
	tx, err := e.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var stamp, created, updated string
	var revised any
	err = tx.QueryRowContext(ctx, `SELECT t.created_at,o.created_at,o.updated_at,a.revision
 FROM review_execution_attempts a
 JOIN review_operations o ON o.id=a.operation_id AND o.project_id=a.project_id
 JOIN review_execution_config c ON c.project_id=o.project_id AND c.revision=o.configuration_revision
 JOIN review_execution_transitions t ON t.attempt_id=a.id AND t.revision=a.revision AND t.state=a.state
 WHERE ((a.provider=? AND a.account=?) OR (o.channel='cli' AND (`+cliRecoveryAccounts+`))) AND a.id=? AND o.channel IN ('cli','hosted')
 AND a.state IN ('completed','held','failed','cancelled','rate_limited')
 AND ((o.attempt_id=a.id AND o.state=a.state)
 OR (((o.channel='hosted' AND t.reason='hosted_allowance_cooldown') OR (o.channel='cli' AND t.reason='allowance_exhausted')) AND a.state='held' AND a.anchor_json='null' AND a.intent='' AND a.external_id=''
 AND EXISTS(SELECT 1 FROM review_operation_waits w WHERE w.operation_id=o.id AND w.baseline_attempt_id IS NOT NULL))
 OR (o.channel='cli' AND t.reason='cli_draft_wait' AND a.state='held' AND a.anchor_json='null' AND a.intent='' AND a.external_id=''))
 AND NOT EXISTS(SELECT 1 FROM review_execution_reservations r WHERE r.attempt_id=a.id)
 AND json_valid(c.body_json) AND json_extract(c.body_json,'$.capability_id')=?`, append(append([]any{capability.Provider, capability.Account}, capability.cliRecoveryArguments()...), attemptID, capabilityID)...).Scan(&stamp, &created, &updated, &revised)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	revision, revisionOK := retentionWorkspaceRevision(revised)
	at, valid := attemptRecordedTime(stamp)
	start, startOK := attemptRecordedTime(created)
	last, lastOK := attemptRecordedTime(updated)
	if !revisionOK || !valid || !startOK || !lastOK || last.Before(start) || at.Before(start) || at.After(last) {
		return false, workspaceRecordFailure()
	}
	rows, err := tx.QueryContext(ctx, `SELECT revision,created_at FROM review_execution_transitions WHERE attempt_id=? ORDER BY revision`, attemptID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	previous, expected := start, int64(1)
	for rows.Next() {
		var value any
		var raw string
		if err := rows.Scan(&value, &raw); err != nil {
			return false, err
		}
		rev, revOK := retentionWorkspaceRevision(value)
		current, ok := attemptRecordedTime(raw)
		if !revOK || !ok || rev != expected || current.Before(previous) || current.After(at) {
			return false, workspaceRecordFailure()
		}
		previous, expected = current, expected+1
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if expected != revision+1 || !previous.Equal(at) {
		return false, workspaceRecordFailure()
	}
	return !at.After(now.Add(-5 * time.Minute)), nil
}
