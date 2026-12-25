package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// One saved row that cannot be read must hold only the PR it belongs to
// (24 Dec 2026: one CLI allowance answer stopped planning on every project and
// restarted the service for 90 minutes). Its owner stays held, everything else
// goes on, and the row is reported as a health issue instead of being skipped
// silently.

// unreadableHold is the hold of a PR whose own saved records cannot be read.
const unreadableHold = "review_evidence_unavailable"

const (
	unreadableReportEvery = 10 * time.Minute
	unreadableReportLimit = 256
	// A row that belongs to no single request or project is checked again
	// after this long, without stopping the selection workers.
	unreadableRetryDelay = 5 * time.Second
)

// storedRecordRefused reports a saved row that was read but is not valid. Call
// it only inside the transaction that read the row. There a failed query is
// still a driver or context error, so these codes can only come from checking
// the row itself; outside, core gives failed queries the same code.
func storedRecordRefused(err error) bool {
	if err == nil {
		return false
	}
	var failure *core.Error
	if automaticProjectRefused(err) || errors.As(err, &failure) {
		return failure == nil || failure.Code == "storage_unavailable" || failure.Code == "not_found"
	}
	return strings.HasPrefix(err.Error(), "sql: Scan error on column") || strings.Contains(err.Error(), "malformed JSON")
}

// refuseRow keeps an unreadable row with the project or request being handled.
// Without it the row would look like failed storage, which stops the worker.
// Inside a write transaction, mark only the reads with it: core gives a failed
// write the same code.
func refuseRow(err error) error {
	if automaticProjectRefused(err) || !storedRecordRefused(err) {
		return err
	}
	return &automaticProjectStateError{err}
}

// refusedLocally applies refuseRow to a transaction that only reads.
func refusedLocally(read func(context.Context, *sql.Tx) error) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, tx *sql.Tx) error {
		err := read(ctx, tx)
		if ctx.Err() != nil {
			return err
		}
		return refuseRow(err)
	}
}

// unreadableResult is an earlier review result that cannot be read. It is
// reported, and holds nothing back but the merge.
type unreadableResult struct{ error }

func (e *unreadableResult) Unwrap() error { return e.error }

// predecessorUnreadable holds a request because it cannot be proven that an
// earlier one, already reported, does not block it.
type predecessorUnreadable struct{ error }

func (e *predecessorUnreadable) Unwrap() error { return e.error }

type unreadableRecord struct {
	project, operation, cause string
	pull                      int64
	// shared rows can also hold other PRs: a Hosted cooldown and the queue's
	// history cover the whole project.
	shared bool
	// result rows hold nothing but the merge.
	result bool
	// settled says what FireController did by itself, once nothing is held.
	settled string
}

// noteUnreadable remembers a skipped row. It never writes, so any transaction
// may call it; reportUnreadable raises the health issue afterwards.
func (e *Engine) noteUnreadable(project string, pull int64, operation string, err error) {
	record := unreadableRecord{project: project, pull: pull, operation: operation, cause: workerFailureCode(err)}
	var earlier *predecessorUnreadable
	record.shared = errors.As(err, &earlier)
	var finished *unreadableResult
	record.result = errors.As(err, &finished)
	var failure *core.Error
	if errors.As(err, &failure) {
		record.cause = failure.Message
	}
	key := fmt.Sprintf("%s/%d", project, pull)
	if operation != "" && !record.result {
		// Its own turn: a mark for the PR alone must not delay putting the
		// request right.
		key += "/" + operation
	}
	now := time.Now()
	e.unreadableMu.Lock()
	defer e.unreadableMu.Unlock()
	e.seenUnreadable(project, pull, now)
	if e.unreadableNext[key].After(now) {
		if _, waiting := e.unreadablePending[key]; waiting && record.shared {
			e.unreadablePending[key] = record
		}
		return
	}
	for known, next := range e.unreadableNext {
		if !next.After(now) {
			delete(e.unreadableNext, known)
		}
	}
	if len(e.unreadableNext) >= unreadableReportLimit {
		return
	}
	if e.unreadableNext == nil {
		e.unreadableNext, e.unreadablePending = map[string]time.Time{}, map[string]unreadableRecord{}
	}
	e.unreadableNext[key] = now.Add(unreadableReportEvery)
	e.unreadablePending[key] = record
}

// noteSettled reports damage that FireController has just put right by itself.
func (e *Engine) noteSettled(hold RecordHold, done string) {
	e.unreadableMu.Lock()
	defer e.unreadableMu.Unlock()
	if e.unreadablePending == nil {
		e.unreadablePending = map[string]unreadableRecord{}
	}
	if e.unreadableNext == nil {
		e.unreadableNext = map[string]time.Time{}
	}
	e.unreadablePending["settled/"+hold.key()] = unreadableRecord{project: hold.ProjectID, pull: hold.PullNumber, operation: hold.OperationID, settled: done}
}

// noteUnreadableOperation names the PR of a row known only by its request.
func (e *Engine) noteUnreadableOperation(ctx context.Context, q EvidenceQuery, project, operation string, err error) {
	var pull int64
	var withdrawn bool
	if q.QueryRowContext(ctx, `SELECT pull_number,state='cancelled' AND reason='`+unreadableWithdrawnReason+`' FROM review_operations WHERE project_id=? AND id=?`, project, operation).Scan(&pull, &withdrawn) != nil {
		pull = 0
	}
	if withdrawn {
		return // Already replaced; its damaged records hold nothing back.
	}
	e.noteUnreadable(project, pull, operation, err)
}

// reportUnreadable raises one health issue per PR with unreadable rows. A
// failed report is tried again with the next pass.
func (e *Engine) reportUnreadable(ctx context.Context) {
	e.unreadableMu.Lock()
	pending := e.unreadablePending
	e.unreadablePending = map[string]unreadableRecord{}
	e.unreadableMu.Unlock()
	for key, record := range pending {
		slog.WarnContext(ctx, "Saved review record cannot be read", "project_id", record.project, "pull_number", record.pull, "cause", record.cause)
		refiled := e.refileReported(ctx, record)
		if e.reportRecordFault == nil {
			continue
		}
		detail := "FireController cannot read a saved review record. "
		if record.pull > 0 {
			detail = fmt.Sprintf("FireController cannot read a saved review record of PR #%d. Only that PR is held; other PRs go on. ", record.pull)
			if record.result {
				detail = fmt.Sprintf("FireController cannot read an earlier review result of PR #%d. New reviews of the PR go on and the unreadable one counts as a used round, but the PR cannot pass the merge check. ", record.pull)
			}
			if record.shared {
				detail = fmt.Sprintf("FireController cannot read a saved review record of PR #%d. PRs behind it on the same project may wait too. ", record.pull)
			}
		}
		if record.settled != "" {
			detail = record.settled
		}
		if refiled != "" {
			detail = refiled
		}
		// Operators read this for every project, so it names the project.
		var project string
		if e.store.DB().QueryRowContext(ctx, `SELECT name FROM projects WHERE id=?`, record.project).Scan(&project) == nil {
			detail += "Project: " + project + ". "
		}
		if record.operation != "" {
			detail += "Request " + record.operation + ". "
		}
		if err := e.reportRecordFault(ctx, fmt.Sprintf("%s%s/%d", unreadableSubject, record.project, record.pull), detail+record.cause); err != nil {
			slog.WarnContext(ctx, "Unreadable review record not reported", "project_id", record.project, "error", err)
			e.unreadableMu.Lock()
			delete(e.unreadableNext, key)
			e.unreadableMu.Unlock()
		}
	}
}

// WithRecordFaultReporter raises a health issue for a saved review record that
// cannot be read. It is called outside every transaction.
func WithRecordFaultReporter(report func(ctx context.Context, subject, detail string) error) EngineOption {
	return func(e *Engine) { e.reportRecordFault = report }
}

// requireOwnCLIAllowances refuses a request whose own earlier allowance answers
// cannot be read. Login-wide forecasts skip such rows, so this is what keeps a
// request with a missing or damaged cooldown from starting.
func requireOwnCLIAllowances(ctx context.Context, q EvidenceQuery, o Operation) error {
	rows, err := q.QueryContext(ctx, `SELECT a.id FROM review_execution_attempts a JOIN review_cli_preflight p ON p.attempt_id=a.id WHERE a.project_id=? AND a.operation_id=? ORDER BY a.rowid DESC LIMIT ?`, o.ProjectID, o.ID, cliCapacityObservationCandidates)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range ids {
		a, err := readAttempt(ctx, q, o.ProjectID, id)
		if err != nil {
			return err
		}
		if _, err = readCLIAllowanceRecord(ctx, q, o, a); err != nil && !errors.Is(err, errAllowanceObservationAbsent) {
			return err
		}
	}
	return nil
}
