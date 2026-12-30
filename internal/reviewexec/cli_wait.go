package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"
)

// The original per-operation schedule is retained for historical validation.
// The account-wide scheduling floor below controls actual fresh probes.
func cliRetryDelay(previous int64) time.Duration {
	if previous > 3 {
		previous = 3
	}
	return min(time.Minute*time.Duration(1<<previous), 5*time.Minute)
}

func historicalCLIExhaustionOperation(ctx context.Context, q EvidenceQuery, o Operation, a Attempt) (Operation, error) {
	if o.Channel != "cli" || a.OperationID != o.ID || a.ProjectID != o.ProjectID || a.State != "held" || a.Anchor != nil || a.Intent != "" || a.ExternalID != "" {
		return Operation{}, waitUnavailable()
	}
	var state, reason string
	if err := q.QueryRowContext(ctx, `SELECT state,reason FROM review_execution_transitions WHERE attempt_id=? AND revision=?`, a.ID, a.Revision).Scan(&state, &reason); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Operation{}, waitUnavailable()
		}
		return Operation{}, err
	}
	if state != "held" || reason != "allowance_exhausted" {
		return Operation{}, waitUnavailable()
	}
	var owns bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operation_waits WHERE operation_id=? AND baseline_attempt_id IS NOT NULL)`, o.ID).Scan(&owns); err != nil {
		return Operation{}, err
	}
	if !owns {
		return Operation{}, waitUnavailable()
	}
	o.AttemptID, o.State, o.Reason, o.Wait = a.ID, "held", reason, nil
	return o, nil
}

// The deadline derives solely from the retained unused transition, never from
// FullCapacityInMS (which does not identify the next available review slot).
func cliExhaustionRecordedAt(ctx context.Context, q EvidenceQuery, a Attempt) (time.Time, error) {
	var at string
	if err := q.QueryRowContext(ctx, `SELECT created_at FROM review_execution_transitions WHERE attempt_id=? AND revision=? AND state='held' AND reason='allowance_exhausted'`, a.ID, a.Revision).Scan(&at); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, waitUnavailable()
		}
		return time.Time{}, err
	}
	ended, valid := attemptRecordedTime(at)
	if !valid {
		return time.Time{}, waitUnavailable()
	}
	return ended, nil
}

func cliExhaustionDeadline(ctx context.Context, q EvidenceQuery, a Attempt) (time.Time, error) {
	ended, err := cliExhaustionRecordedAt(ctx, q, a)
	if err != nil {
		return time.Time{}, err
	}
	at := ended.UTC().Format(time.RFC3339Nano)
	var previous int64
	// Three earlier exhaustions already reach the delay cap. Do not count the
	// entire retained history again for every attempt during snapshot checks.
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM review_execution_transitions t JOIN review_execution_attempts a ON a.id=t.attempt_id WHERE a.operation_id=? AND t.state='held' AND t.reason='allowance_exhausted' AND rtrim(t.created_at,'Z')<rtrim(?,'Z') LIMIT 3)`, a.OperationID, at).Scan(&previous); err != nil {
		return time.Time{}, err
	}
	lineage, err := readIntentLineage(ctx, q, a.ProjectID, a.OperationID)
	if err != nil {
		return time.Time{}, err
	}
	if lineage != nil {
		previous += int64(lineage.CLIExhaustions)
	}
	return ended.Add(cliRetryDelay(previous)), nil
}

func (e *Engine) ScheduleCLICooldown(ctx context.Context, project, attemptID string, revision int64) (Attempt, error) {
	var result Attempt
	err := e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		result, err = e.scheduleCLICooldown(ctx, tx, project, attemptID, revision)
		return err
	})
	if err == nil {
		e.notifyOperation(result.OperationID)
	}
	return result, err
}

func (e *Engine) scheduleCLICooldown(ctx context.Context, tx *sql.Tx, project, attemptID string, revision int64) (Attempt, error) {
	a, err := readAttempt(ctx, tx, project, attemptID)
	if err != nil {
		return Attempt{}, err
	}
	o, err := readOperationBase(ctx, tx, project, a.OperationID)
	if err != nil {
		return Attempt{}, err
	}
	if a.Revision != revision || a.State != "preparing" || o.State != "preparing" || o.AttemptID != a.ID || o.Channel != "cli" || a.Anchor != nil || a.Intent != "" || a.ExternalID != "" || a.Revision == math.MaxInt64 || o.Revision == math.MaxInt64 {
		return Attempt{}, conflict()
	}
	record, err := readCLIAllowanceRecord(ctx, tx, o, a)
	if err != nil {
		return Attempt{}, err
	}
	if record.Observation.Remaining != 0 {
		return Attempt{}, waitUnavailable()
	}
	at, err := attemptRecordingStamp(ctx, tx, o, &a, e.sampleExecutionTime())
	if err != nil {
		return Attempt{}, err
	}
	return e.retainAllowanceWait(ctx, tx, o, a, "allowance_exhausted", at, func(held Attempt) (time.Time, error) {
		return cliExhaustionDeadline(ctx, tx, held)
	})
}

// CLI does not report the next available slot. This is the account-wide
// fallback when a conservative local recheck estimate is unavailable. The
// provider's full-capacity estimate is never a next-slot estimate.
const cliExhaustionRecheckInterval = 10 * time.Minute

func (e *Engine) cliAccountRetryDeadline(ctx context.Context, q EvidenceQuery, capability Capability, now time.Time) (time.Time, error) {
	// First validate the projected future winner as before. Then separately
	// inspect the latest retained exhaustion for this exact login within the
	// longest supported window. A complete cohort may outlast the fallback.
	// The newest exhaustion supersedes any earlier account estimate.
	var project, id, retryAt string
	var floor time.Time
	err := q.QueryRowContext(ctx, `SELECT o.project_id,o.id,w.retry_not_before FROM review_operation_waits w INDEXED BY review_waits_live_retry
		CROSS JOIN review_operations o ON o.id=w.operation_id
		CROSS JOIN review_execution_attempts a ON a.id=w.baseline_attempt_id
		WHERE o.channel='cli' AND o.reason<>'`+unreadableWithdrawnReason+`' AND a.provider=? AND a.account=? AND w.retry_not_before<>''
		AND rtrim(w.retry_not_before,'Z')>rtrim(?,'Z')
		ORDER BY rtrim(w.retry_not_before,'Z') DESC LIMIT 1`, capability.Provider, capability.Account, now.UTC().Format(time.RFC3339Nano)).Scan(&project, &id, &retryAt)
	if err == nil {
		o, err := readOperationBase(ctx, q, project, id)
		if err == nil && (o.Wait == nil || o.Wait.RetryNotBefore == "") {
			err = waitUnavailable()
		}
		if storedRecordRefused(err) {
			// It holds its own request. Its saved time, when it is possible at
			// all, still holds the login: that may be the only trace of a limit.
			e.noteUnreadableOperation(ctx, q, project, id, err)
			if at, timeErr := time.Parse(time.RFC3339Nano, retryAt); timeErr == nil && !at.After(now.Add(maxCLIRollingWindow)) {
				floor = at
			}
		} else if err != nil {
			return time.Time{}, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, err
	}
	due, err := e.cliExhaustionFloor(ctx, q, capability, now)
	if err != nil || due.After(floor) {
		return due, err
	}
	return floor, nil
}

// cliExhaustionFloor reads the login's newest recorded exhaustion.
func (e *Engine) cliExhaustionFloor(ctx context.Context, q EvidenceQuery, capability Capability, now time.Time) (time.Time, error) {
	var project, id string
	var attemptID, recordedAt string
	err := q.QueryRowContext(ctx, `SELECT o.project_id,o.id,a.id,t.created_at FROM review_execution_transitions t INDEXED BY review_transitions_exhaustion_time
		CROSS JOIN review_execution_attempts a ON a.id=t.attempt_id AND a.revision=t.revision
		CROSS JOIN review_operations o ON o.id=a.operation_id
		CROSS JOIN review_operation_waits w ON w.operation_id=o.id
		WHERE o.channel='cli' AND o.reason<>'`+unreadableWithdrawnReason+`' AND a.provider=? AND a.account=? AND a.id<>o.attempt_id
		AND t.state='held' AND t.reason='allowance_exhausted'
		AND rtrim(t.created_at,'Z')>rtrim(?,'Z')
		ORDER BY rtrim(t.created_at,'Z') DESC,a.id DESC LIMIT 1`, capability.Provider, capability.Account, now.Add(-maxCLIRollingWindow).UTC().Format(time.RFC3339Nano)).Scan(&project, &id, &attemptID, &recordedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	ended, ok := attemptRecordedTime(recordedAt)
	if !ok {
		return time.Time{}, waitUnavailable()
	}
	fallback := ended.Add(cliExhaustionRecheckInterval)
	record, err := readCLIAccountExhaustion(ctx, q, project, id, attemptID)
	if err != nil {
		// An unreadable answer cannot extend the fallback, which needs only
		// the recorded time. Failed storage still surfaces.
		if !storedRecordRefused(err) {
			return time.Time{}, err
		}
		e.noteUnreadableOperation(ctx, q, project, id, err)
		if !now.Before(fallback) {
			return time.Time{}, nil
		}
		return fallback, nil
	}
	due := fallback
	if !now.Before(ended) {
		if estimate := retainedCLIQuotaEstimate(ctx, q, record, ended); !estimate.IsZero() {
			due = estimate
		}
	}
	if !now.Before(due) {
		return time.Time{}, nil
	}
	// A newer positive observation from an already-started preparation
	// can supersede the scheduled recheck, but only while it is fresh and unspent.
	// This is local retained evidence, never another provider query.
	remaining, positiveAt, err := e.latestCLICapacityAllowance(ctx, q, record.Provider, record.Account)
	if err != nil {
		return time.Time{}, err
	}
	exhaustedAt := mustWaitTime(record.Observation.ObservedAt)
	if remaining > 0 && positiveAt.After(exhaustedAt) && freshAllowanceObservation(positiveAt.Format(time.RFC3339Nano), now) {
		admitted, err := cliAdmittedSince(ctx, q, record.Provider, record.Account, "", positiveAt)
		if err != nil {
			return time.Time{}, err
		}
		var preparing int64
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM review_execution_reservations r
			JOIN review_execution_attempts a ON a.id=r.attempt_id
			WHERE r.provider=? AND r.account=? AND r.action_class='cli'
			AND r.execution_ended_at='' AND a.state='preparing'`, record.Provider, record.Account).Scan(&preparing); err != nil {
			return time.Time{}, err
		}
		if remaining > admitted+preparing {
			return time.Time{}, nil
		}
	}
	return due, nil
}

func readCLIAccountExhaustion(ctx context.Context, q EvidenceQuery, project, operationID, attemptID string) (cliAllowanceRecord, error) {
	o, err := readOperationBase(ctx, q, project, operationID)
	if err != nil {
		return cliAllowanceRecord{}, waitDependencyError(err)
	}
	if o.Wait == nil || o.Wait.RetryNotBefore == "" {
		return cliAllowanceRecord{}, waitUnavailable()
	}
	a, err := readAttempt(ctx, q, project, attemptID)
	if err != nil {
		return cliAllowanceRecord{}, waitDependencyError(err)
	}
	original, err := historicalCooldownOperation(ctx, q, o, a)
	if err != nil {
		return cliAllowanceRecord{}, waitDependencyError(err)
	}
	record, err := readCLIAllowanceRecord(ctx, q, original, a)
	if err != nil {
		return cliAllowanceRecord{}, waitDependencyError(err)
	}
	if record.Observation.Remaining != 0 {
		return cliAllowanceRecord{}, waitUnavailable()
	}
	return record, nil
}
