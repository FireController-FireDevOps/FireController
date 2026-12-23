package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// cliAdmissionMargin treats still-live runs admitted shortly before an
// allowance observation as not yet reflected in it.
const cliAdmissionMargin = 5 * time.Minute

const cliCapacityObservationCandidates = 8

// CLICapacityBusyReason returns an unused CLI preparation to its queue when the
// account's parallel limit or observed allowance is already spoken for.
const CLICapacityBusyReason = "cli_capacity_busy"

// historicalCLICapacityBusyOperation restores local ownership for an unused,
// detached preparation. It does not grant a permit or establish a fallback
// for the currently attached attempt.
func historicalCLICapacityBusyOperation(ctx context.Context, q EvidenceQuery, o Operation, a Attempt) (Operation, bool, error) {
	var reason string
	if err := q.QueryRowContext(ctx, `SELECT reason FROM review_execution_transitions WHERE attempt_id=? AND revision=?`, a.ID, a.Revision).Scan(&reason); err != nil {
		return Operation{}, false, err
	}
	if reason != CLICapacityBusyReason {
		return Operation{}, false, nil
	}
	if o.Channel != "cli" || a.OperationID != o.ID || a.ProjectID != o.ProjectID || a.ID == o.AttemptID || a.State != "held" || a.Revision != 2 || a.Anchor != nil || a.Intent != "" || a.ExternalID != "" {
		return Operation{}, false, waitUnavailable()
	}
	var startedAt, heldAt string
	var occupied bool
	err := q.QueryRowContext(ctx, `SELECT first.created_at,last.created_at,
		EXISTS(SELECT 1 FROM review_execution_transitions WHERE attempt_id=first.attempt_id AND revision NOT IN (1,2))
		OR EXISTS(SELECT 1 FROM review_execution_reservations WHERE attempt_id=first.attempt_id)
		OR EXISTS(SELECT 1 FROM review_execution_evidence WHERE attempt_id=first.attempt_id)
		FROM review_execution_transitions first
		JOIN review_execution_transitions last ON last.attempt_id=first.attempt_id AND last.revision=2
		WHERE first.attempt_id=? AND first.revision=1 AND first.state='preparing' AND first.reason='preparing'
		AND last.state='held' AND last.reason=? AND first.external_id='' AND last.external_id=''`, a.ID, CLICapacityBusyReason).Scan(&startedAt, &heldAt, &occupied)
	if err != nil {
		return Operation{}, false, waitDependencyError(err)
	}
	started, startOK := attemptRecordedTime(startedAt)
	held, holdOK := attemptRecordedTime(heldAt)
	if occupied || !startOK || !holdOK || held.Before(started) {
		return Operation{}, false, waitUnavailable()
	}
	o.AttemptID, o.State, o.Reason, o.Wait = a.ID, "held", CLICapacityBusyReason, nil
	return o, true, nil
}

// WithCLIParallelLimit sets how many CLI review processes one provider account
// may run at once. The observed provider allowance can lower it further.
func WithCLIParallelLimit(limit int) EngineOption {
	return func(e *Engine) {
		if limit >= 1 && limit <= 16 {
			e.cliParallelLimit = int64(limit)
		}
	}
}

func (e *Engine) cliLimit() int64 {
	if e.cliParallelLimit < 1 {
		return 1
	}
	return e.cliParallelLimit
}

// maxCLIWorkerSlots bounds the supervisor's CLI workers. The live
// settings.review.cli_slots value (default 4: CLI processes share the
// controller's 1536 MiB memory limit, one review peaked at 215 MiB; Ben,
// 11 Dec 2026) gates how many of them may start a run.
const maxCLIWorkerSlots = 16

// cliWorkerSlots is the parallel limit times the distinct CLI logins across
// capabilities, capped at maxCLIWorkerSlots. The instance slot setting,
// per-login limits and allowance still gate each start.
func (e *Engine) cliWorkerSlots() int64 {
	type login struct{ provider, account string }
	logins := map[login]bool{}
	for _, capability := range e.capabilities {
		if !slices.Contains(capability.Channels, "cli") {
			continue
		}
		for _, account := range capability.cliAccounts(capability.cliPooled("cli")) {
			logins[login{account.Provider, account.Account}] = true
		}
	}
	return min(e.cliLimit()*int64(max(len(logins), 1)), maxCLIWorkerSlots)
}

// cliInstanceFull reports whether the instance already runs as many CLI
// reviews as settings.review.cli_slots allows.
func cliInstanceFull(ctx context.Context, q EvidenceQuery) (bool, error) {
	slots := 4
	if tx, ok := q.(*sql.Tx); ok {
		slots, _ = opvars.IntSetting(ctx, tx, "", settingsmodel.CLISlots)
	}
	var live int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM review_execution_reservations WHERE action_class='cli' AND execution_ended_at=''`).Scan(&live); err != nil {
		return false, err
	}
	return live >= slots, nil
}

// cliAccountFree returns how many more CLI runs the account may start. It is
// read in the caller's transaction; a write transaction makes it atomic.
func (e *Engine) cliAccountFree(ctx context.Context, q EvidenceQuery, provider, account string) (int64, error) {
	var live, preparing int64
	if err := q.QueryRowContext(ctx, `SELECT count(*),COALESCE(SUM(a.state='preparing'),0) FROM review_execution_reservations r JOIN review_execution_attempts a ON a.id=r.attempt_id WHERE r.provider=? AND r.account=? AND r.action_class='cli' AND r.execution_ended_at=''`, provider, account).Scan(&live, &preparing); err != nil {
		return 0, err
	}
	free := e.cliLimit() - live
	if free <= 0 {
		return 0, nil
	}
	allowance, at, err := latestCLICapacityAllowance(ctx, q, provider, account)
	if err != nil {
		return 0, err
	}
	if at.IsZero() {
		// A missing optional forecast does not authorize a run. The fresh,
		// attempt-bound admission check still owns the allowance proof.
		return free, nil
	}
	admitted, err := cliAdmittedSince(ctx, q, provider, account, "", at)
	if err != nil {
		return 0, err
	}
	quota := allowance - admitted - preparing
	// With nothing running, one preparation may refresh a stale observation;
	// its own allowance check still refuses an exhausted account.
	if live == 0 && quota < 1 {
		quota = 1
	}
	return min(free, quota), nil
}

// cliObservedSQL is the indexed observation time, qualified for alias p.
var cliObservedSQL = strings.ReplaceAll(core.ReviewCLIPreflightObservedSQL, "body_json", "p.body_json")

// Canonical observations are UTC RFC3339Nano. Within one indexed millisecond,
// right-padding the fractional digits makes their text order chronological.
var cliObservedFractionSQL = "CASE WHEN substr(json_extract(p.body_json,'$.observation.observed_at'),20,1)='.' THEN substr(substr(json_extract(p.body_json,'$.observation.observed_at'),21,length(json_extract(p.body_json,'$.observation.observed_at'))-21)||'000000000',1,9) ELSE '000000000' END"

var cliCapacityCandidateSQL = `SELECT a.project_id, a.id
	FROM review_cli_preflight p INDEXED BY review_cli_preflight_observed
	CROSS JOIN review_execution_attempts a ON a.id=p.attempt_id
	WHERE a.provider=? AND a.account=? AND ` + cliObservedSQL + ` IS NOT NULL
	ORDER BY ` + cliObservedSQL + ` DESC, ` + cliObservedFractionSQL + ` DESC, a.id LIMIT ?`

// The newest candidate is not necessarily valid or still bound to the
// account. Validate a bounded set with the authoritative allowance reader,
// skipping damaged records rather than laundering them into account state.
func latestCLICapacityAllowance(ctx context.Context, q EvidenceQuery, provider, account string) (int64, time.Time, error) {
	rows, err := q.QueryContext(ctx, cliCapacityCandidateSQL, provider, account, cliCapacityObservationCandidates)
	if err != nil {
		return 0, time.Time{}, err
	}
	type candidate struct{ project, id string }
	ids := make([]candidate, 0, cliCapacityObservationCandidates)
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.project, &c.id); err != nil {
			rows.Close()
			return 0, time.Time{}, err
		}
		ids = append(ids, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, time.Time{}, err
	}
	var remaining int64
	var observed time.Time
	for _, c := range ids {
		a, err := readAttemptRow(ctx, q, c.project, c.id, true)
		if err != nil {
			if storedAllowanceUnavailable(allowanceDependencyError(err)) || isStoredUnavailable(err, storedReviewAdmission) {
				continue
			}
			return 0, time.Time{}, err
		}
		o, err := readOperationIdentity(ctx, q, a.ProjectID, a.OperationID)
		if err != nil {
			if storedAllowanceUnavailable(allowanceDependencyError(err)) || isRetainedOperationDecodeError(err) {
				continue
			}
			return 0, time.Time{}, err
		}
		record, err := readCLIAllowanceRecord(ctx, q, o, a)
		if err != nil {
			if storedAllowanceUnavailable(err) || errors.Is(err, errAllowanceObservationAbsent) {
				continue
			}
			if isWaitUnavailable(err) {
				// One request's broken history must not stop every CLI review.
				slog.WarnContext(ctx, "CLI allowance answer skipped", "project_id", a.ProjectID, "attempt_id", a.ID, "reason", "cli_wait_history_unavailable")
				continue
			}
			return 0, time.Time{}, err
		}
		at, valid := attemptRecordedTime(record.Observation.ObservedAt)
		if valid && at.After(observed) {
			observed, remaining = at, record.Observation.Remaining
		}
	}
	return remaining, observed, nil
}

func cliAdmittedSince(ctx context.Context, q EvidenceQuery, provider, account, except string, at time.Time) (int64, error) {
	var count int64
	// A just-admitted run may start after the observation. Keep accounting
	// for it across process exit and settlement unless bounded journal
	// evidence places completion strictly before the observation.
	cutoff := at.UTC().Format(time.RFC3339Nano)
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM review_execution_transitions t INDEXED BY review_transitions_admitted
		CROSS JOIN review_execution_attempts a ON a.id=t.attempt_id CROSS JOIN review_operations o ON o.id=a.operation_id
		WHERE t.reason='admitted' AND rtrim(t.created_at,'Z')>=rtrim(?,'Z') AND o.channel='cli' AND a.provider=? AND a.account=? AND a.id<>?
		AND (julianday(t.created_at)>=julianday(?) OR (
			julianday(t.created_at)>julianday(?)
			AND NOT EXISTS (SELECT 1 FROM review_execution_reservations r
				WHERE r.attempt_id=a.id AND r.action_class='cli'
				AND julianday(r.execution_ended_at)>=julianday(t.created_at) AND julianday(r.execution_ended_at)<julianday(?))
			AND NOT EXISTS (SELECT 1 FROM review_execution_transitions completed
				WHERE completed.attempt_id=a.id AND completed.revision=a.revision AND completed.revision>t.revision
				AND completed.state=a.state AND completed.state IN ('completed','failed','cancelled','rate_limited')
				AND julianday(completed.created_at)>=julianday(t.created_at) AND julianday(completed.created_at)<julianday(?))
		))`, at.Add(-cliAdmissionMargin-time.Second).UTC().Format(time.RFC3339Nano), provider, account, except, cutoff, at.Add(-cliAdmissionMargin).UTC().Format(time.RFC3339Nano), cutoff, cutoff).Scan(&count)
	return count, err
}

// requireCLIAdmissionCapacity is the atomic final check before a CLI attempt
// becomes active: the parallel limit and the attempt's own allowance
// observation must both leave room after every other admitted run.
func (e *Engine) requireCLIAdmissionCapacity(ctx context.Context, tx *sql.Tx, o Operation, a Attempt) error {
	busy := core.Fail(CLICapacityBusyReason, "Other CLI reviews already use this account's parallel limit or allowance; the request stays queued.", 409)
	var active int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM review_execution_reservations r JOIN review_execution_attempts a ON a.id=r.attempt_id WHERE r.provider=? AND r.account=? AND r.action_class='cli' AND r.execution_ended_at='' AND a.state<>'preparing' AND a.id<>?`, a.Provider, a.Account, a.ID).Scan(&active); err != nil {
		return err
	}
	if active >= e.cliLimit() {
		return busy
	}
	record, err := readCLIAllowanceRecord(ctx, tx, o, a)
	if errors.Is(err, errAllowanceObservationAbsent) {
		// Only the parallel limit applies without an observation; the trusted
		// CLI driver always records one during preparation.
		return nil
	}
	if err != nil {
		return err
	}
	at, err := time.Parse(time.RFC3339Nano, record.Observation.ObservedAt)
	if err != nil {
		return allowanceUnavailable()
	}
	admitted, err := cliAdmittedSince(ctx, tx, a.Provider, a.Account, a.ID, at)
	if err != nil {
		return err
	}
	if admitted >= record.Observation.Remaining {
		return busy
	}
	return nil
}
