package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// A review whose own records are damaged may still be running, and nothing
// that reads it can tell. It must not stop the service, the other reviews or
// their observer. It ends by itself once its process is known to be gone or
// GitHub shows that CodeRabbit is done; otherwise the coordinator ends it.

const (
	// unreadableEndGrace is how long after CodeRabbit's check ended a Hosted
	// review counts as ended, so a result published around the end is there.
	unreadableEndGrace = 5 * time.Minute
	// unreadableHostedLimit is how long GitHub must show no running check
	// before a Hosted review counts as ended without one.
	unreadableHostedLimit = 2 * time.Hour
	// unreadableAskAfter is the time that GitHub's answer may still take then.
	unreadableAskAfter = 15 * time.Minute
)

func runningState(state string) bool {
	return state == "preparing" || state == "posting" || state == "active" || state == "uncertain"
}

// unlessRefused runs work in its own savepoint. When a damaged record refuses
// it, its writes are undone and the refusal is returned on its own.
func unlessRefused(ctx context.Context, tx *sql.Tx, work func() error) (refused, err error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT unreadable_record`); err != nil {
		return nil, err
	}
	refused = work()
	if damaged, err := damagedRecord(ctx, refused); err != nil {
		return nil, err
	} else if damaged {
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO unreadable_record`); err != nil {
			return nil, err
		}
	}
	_, err = tx.ExecContext(ctx, `RELEASE unreadable_record`)
	return refused, err
}

// driveReview marks a request as worked on by a driver of this process.
func (e *Engine) driveReview(operation string) (done func()) {
	e.unreadableMu.Lock()
	defer e.unreadableMu.Unlock()
	if e.driving == nil {
		e.driving = map[string]bool{}
	}
	e.driving[operation] = true
	return func() {
		e.unreadableMu.Lock()
		defer e.unreadableMu.Unlock()
		delete(e.driving, operation)
	}
}

func (e *Engine) reviewDriven(operation string) bool {
	e.unreadableMu.Lock()
	defer e.unreadableMu.Unlock()
	return e.driving[operation]
}

// skippedRunning remembers a running review whose records had to be skipped,
// for damage that the hold's own reads would not find.
func (e *Engine) skippedRunning(operation string, skipped bool) {
	e.unreadableMu.Lock()
	defer e.unreadableMu.Unlock()
	if !skipped {
		delete(e.unreadableRunning, operation)
		return
	}
	if e.unreadableRunning == nil {
		e.unreadableRunning = map[string]bool{}
	}
	if len(e.unreadableRunning) < unreadableReportLimit {
		e.unreadableRunning[operation] = true
	}
}

// leaveUnreadableAttempt keeps an interrupted review with damaged records as
// it is. The restart still proves that its CLI process ended.
func (e *Engine) leaveUnreadableAttempt(ctx context.Context, tx *sql.Tx, project, attempt string, now time.Time, cause error) error {
	var operation string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT id FROM review_operations WHERE attempt_id=?1 AND project_id=?2 LIMIT 1),(SELECT operation_id FROM review_execution_attempts WHERE id=?1))`, attempt, project).Scan(&operation); err != nil {
		return err
	}
	if e.restartEndsCLI {
		if _, err := tx.ExecContext(ctx, `UPDATE review_execution_reservations SET execution_ended_at=? WHERE attempt_id=? AND action_class='cli' AND execution_ended_at=''`, now.UTC().Format(time.RFC3339Nano), attempt); err != nil {
			return err
		}
	}
	e.skippedRunning(operation, true)
	e.noteUnreadableOperation(ctx, tx, project, operation, cause)
	return nil
}

// runningReviewRefusal repeats the reads that finishing a review makes, and
// returns why the damaged one refuses them, or nil.
func runningReviewRefusal(ctx context.Context, tx *sql.Tx, project, operation string) (refusal, failure error) {
	err := func() error {
		o, err := readOperation(ctx, tx, project, operation)
		if err != nil || !runningState(o.State) {
			return err
		}
		a, err := readAttempt(ctx, tx, project, o.AttemptID)
		if err != nil {
			return err
		}
		if a.OperationID != o.ID || a.State != o.State || a.State != "preparing" && a.Anchor == nil {
			return newStoredUnavailable(storedReviewAdmission, "Stored review admission is unavailable.")
		}
		if _, err = launchPending(ctx, tx, o, a); err != nil {
			return err
		}
		if _, err = attemptRecordingStamp(ctx, tx, o, &a, time.Now()); err != nil {
			return err
		}
		var body string
		if err = tx.QueryRowContext(ctx, `SELECT body_json FROM review_execution_config WHERE project_id=? AND revision=?`, project, o.ConfigurationRevision).Scan(&body); err != nil {
			return err
		}
		if body, err = reviews.ResolveQueueConfiguration(ctx, tx, project, body); err != nil {
			return err
		}
		var c Configuration
		if json.Unmarshal([]byte(body), &c) != nil {
			return newStoredUnavailable(storedConfigurationHistory, "Stored review configuration is unavailable.")
		}
		return nil
	}()
	if errors.Is(err, sql.ErrNoRows) {
		return err, nil
	}
	if damaged, failure := damagedRecord(ctx, err); failure != nil || !damaged {
		return nil, failure
	}
	return err, nil
}

// unlessUnreadable drops a failure that comes from a review whose own records
// are damaged, or that was already ended. Such a review waits for its hold; it
// must not stop the supervisor and every other review.
func (e *Engine) unlessUnreadable(ctx context.Context, failure error, operation string) error {
	if failure == nil || ctx.Err() != nil {
		return failure
	}
	if operation == "" {
		var refusal *core.Error
		if errors.As(failure, &refusal) {
			details, _ := refusal.Details.(map[string]string)
			operation = details["operation_id"]
		}
		if operation == "" {
			return failure
		}
	}
	local, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	left := false
	if err := retryRunSelectionLocal(local, func() error {
		return core.NormalizeStorageError(e.readAdmission(local, func(ctx context.Context, tx *sql.Tx) error {
			var project string
			var ended bool
			err := tx.QueryRowContext(ctx, `SELECT project_id,state='cancelled' AND reason='`+unreadableWithdrawnReason+`' FROM review_operations WHERE id=?`, operation).Scan(&project, &ended)
			if err != nil {
				return err
			}
			if left = ended; ended {
				return nil
			}
			refusal, err := runningReviewRefusal(ctx, tx, project, operation)
			if err != nil {
				return err
			}
			if refusal == nil {
				// Its PR's own limit, pause or settings can refuse it as well.
				var pull int64
				if err := tx.QueryRowContext(ctx, `SELECT pull_number FROM review_operations WHERE id=?`, operation).Scan(&pull); err != nil {
					return err
				}
				holds, err := e.recordHolds(ctx, tx, project, pull)
				if err != nil || len(holds) == 0 {
					return err
				}
				refusal = roundUnavailable()
				e.skippedRunning(operation, true)
			}
			left = true
			e.noteUnreadableOperation(ctx, tx, project, operation, refusal)
			return nil
		}))
	}); err != nil || !left {
		return failure
	}
	slog.WarnContext(ctx, "Review left because its records cannot be read", "operation_id", operation)
	return nil
}

// runningHolds lists the reviews that may still run but cannot be read. Empty
// project means every project, and pull 0 every PR.
func (e *Engine) runningHolds(ctx context.Context, tx *sql.Tx, project string, pull int64) ([]RecordHold, error) {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,CASE WHEN typeof(pull_number)='integer' THEN pull_number ELSE 0 END,CAST(channel AS TEXT),id FROM review_operations INDEXED BY review_operations_pending
 WHERE state IN ('preparing','posting','active','uncertain') AND (?1='' OR project_id=?1) AND (?2=0 OR pull_number=?2) ORDER BY id LIMIT 512`, project, pull)
	if err != nil {
		return nil, err
	}
	var candidates []RecordHold
	for rows.Next() {
		hold := RecordHold{Record: recordRunning}
		if err := rows.Scan(&hold.ProjectID, &hold.PullNumber, &hold.Channel, &hold.OperationID); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, hold)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var holds []RecordHold
	for _, hold := range candidates {
		refusal, err := runningReviewRefusal(ctx, tx, hold.ProjectID, hold.OperationID)
		if err != nil {
			return nil, err
		}
		e.unreadableMu.Lock()
		skipped := e.unreadableRunning[hold.OperationID]
		e.unreadableMu.Unlock()
		if refusal == nil && !skipped {
			continue
		}
		if err := e.fillRunningHold(ctx, tx, &hold); err != nil {
			return nil, err
		}
		holds = append(holds, hold)
	}
	return holds, nil
}

func (e *Engine) fillRunningHold(ctx context.Context, tx *sql.Tx, hold *RecordHold) error {
	kept := keptRows{}
	for _, table := range []struct{ name, where string }{
		{"review_operations", `id=?1`},
		{"review_operation_waits", `operation_id=?1`},
		{"review_execution_attempts", `operation_id=?1 OR id=(SELECT attempt_id FROM review_operations WHERE id=?1)`},
		{"review_execution_transitions", `attempt_id IN (SELECT id FROM review_execution_attempts WHERE operation_id=?1)`},
		{"review_execution_reservations", `attempt_id IN (SELECT id FROM review_execution_attempts WHERE operation_id=?1)`},
	} {
		if err := kept.add(ctx, tx, table.name, table.where, hold.OperationID); err != nil {
			return err
		}
	}
	if e.reviewDriven(hold.OperationID) {
		hold.SettlesByItself = true
	} else {
		// Our process is gone, or the request was only being prepared.
		if err := tx.QueryRowContext(ctx, `SELECT o.state='preparing' OR EXISTS(SELECT 1 FROM review_execution_reservations r WHERE r.attempt_id=o.attempt_id AND r.action_class='cli' AND r.execution_ended_at<>'') FROM review_operations o WHERE o.id=?`, hold.OperationID).Scan(&hold.settles); err != nil {
			return err
		}
		hold.SettlesByItself = hold.settles
		if hold.Channel == "hosted" && !hold.settles {
			// GitHub settles most of these, at the latest after the limit.
			var updated string
			if err := tx.QueryRowContext(ctx, `SELECT CAST(updated_at AS TEXT) FROM review_operations WHERE id=?`, hold.OperationID).Scan(&updated); err != nil {
				return err
			}
			since, known := attemptRecordedTime(updated)
			hold.SettlesByItself = known && time.Since(since) < unreadableHostedLimit+unreadableAskAfter
		}
	}
	return hold.seal(kept)
}

// endUnreadableReview ends a review without reading its records, which stay as
// they were in the fix. No round is counted. A request that was provably never
// sent returns to the queue, where it is filed again.
func (e *Engine) endUnreadableReview(ctx context.Context, tx *sql.Tx, f recordFix) error {
	at := stamp()
	hold := f.hold
	var attempt, actor, worker string
	var revision int64
	var preparing bool
	if err := tx.QueryRowContext(ctx, `SELECT CAST(attempt_id AS TEXT),CAST(actor_id AS TEXT),CAST(worker_id AS TEXT),CASE WHEN typeof(revision)='integer' THEN revision ELSE 1 END,state='preparing' FROM review_operations WHERE project_id=? AND id=?`, hold.ProjectID, hold.OperationID).Scan(&attempt, &actor, &worker, &revision, &preparing); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM review_execution_reservations WHERE attempt_id=?1 OR attempt_id IN (SELECT id FROM review_execution_attempts WHERE operation_id=?2)`, attempt, hold.OperationID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE review_execution_attempts SET state='cancelled',revision=CASE WHEN typeof(revision)='integer' THEN revision+1 ELSE revision END WHERE id=?`, attempt); err != nil {
		return err
	}
	endedAttempt := attempt
	state, reason := "cancelled", unreadableWithdrawnReason
	if preparing {
		sent, err := possiblySent(ctx, tx, hold.OperationID)
		if err != nil {
			return err
		}
		if !sent {
			state, reason, attempt = "queued", "", ""
			if f.action == fixEndedByItself {
				f.action = fixReturned
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE review_operations SET state=?,reason=?,attempt_id=?,revision=?,updated_at=? WHERE id=?`, state, reason, attempt, revision+1, at, hold.OperationID); err != nil {
		return err
	}
	if err := insertRecordFix(ctx, tx, f, at); err != nil {
		return err
	}
	// The website's own copy of the review would otherwise run forever.
	if refused, err := unlessRefused(ctx, tx, func() error { return anyRefusal(publishEndedAttempt(ctx, tx, hold, endedAttempt, actor, worker, at)) }); err != nil {
		return err
	} else if refused != nil {
		slog.WarnContext(ctx, "Ended review not shown as ended", "project_id", hold.ProjectID, "operation_id", hold.OperationID)
	}
	return core.AppendEvent(ctx, tx, core.Scope{ProjectID: hold.ProjectID, PrincipalID: actor, WorkerID: worker}, "review.operation_updated", hold.OperationID, revision+1, struct{}{})
}

// anyRefusal makes every answer of ours, not only damage, undo a step that
// unlessRefused may leave out.
func anyRefusal(err error) error {
	var refusal *core.Error
	if errors.As(err, &refusal) {
		return core.Fail("storage_unavailable", refusal.Message, 500)
	}
	return err
}

func publishEndedAttempt(ctx context.Context, tx *sql.Tx, hold RecordHold, attempt, actor, worker, at string) error {
	if attempt == "" || hold.PullNumber < 1 {
		return nil
	}
	shown := reviews.Attempt{SourceAttemptID: attempt}
	err := tx.QueryRowContext(ctx, `SELECT a.channel,a.head_sha,a.started_at,a.trigger_id FROM review_workspace w JOIN review_attempts a ON a.project_id=w.project_id AND a.snapshot_id=w.snapshot_id
 WHERE w.project_id=? AND a.source='native-executor' AND a.source_attempt_id=? AND a.finished_at=''`, hold.ProjectID, attempt).Scan(&shown.Channel, &shown.HeadSHA, &shown.StartedAt, &shown.TriggerID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	pull, err := currentReviewPull(ctx, tx, hold.ProjectID, hold.PullNumber)
	if err != nil {
		return err
	}
	started, err := time.Parse(time.RFC3339Nano, shown.StartedAt)
	if err != nil {
		return attemptTimingError()
	}
	finished := mustWaitTime(at)
	if finished.Before(started) {
		finished = started
	}
	seconds := int64(finished.Sub(started) / time.Second)
	shown.State, shown.FinishedAt, shown.DurationSeconds = "cancelled", finished.UTC().Format(time.RFC3339Nano), &seconds
	_, err = reviews.PublishNative(ctx, tx, core.Scope{ProjectID: hold.ProjectID, PrincipalID: actor, WorkerID: worker}, reviews.NativePublication{Pull: pull, Attempt: &shown})
	return err
}

// UnreadableHostedRun is a Hosted review whose own records are damaged, with
// what the undamaged ones around it still say.
type UnreadableHostedRun struct {
	hold       RecordHold
	Repository string
	HeadSHA    string
	// SentAt is when CodeRabbit was asked, or zero when that was lost.
	SentAt time.Time
	// QuietSince is the latest time that the review can have been asked for.
	QuietSince time.Time
}

// UnreadableHostedRuns lists the damaged Hosted reviews of one capability.
func (e *Engine) UnreadableHostedRuns(ctx context.Context, capabilityID string) ([]UnreadableHostedRun, error) {
	capability, ok := e.capabilities[capabilityID]
	if !ok {
		return nil, conflict()
	}
	var runs []UnreadableHostedRun
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		runs = nil
		holds, err := e.runningHolds(ctx, tx, "", 0)
		if err != nil {
			return err
		}
		for _, hold := range holds {
			if hold.Channel != "hosted" || hold.settles || e.reviewDriven(hold.OperationID) {
				continue
			}
			run := UnreadableHostedRun{hold: hold}
			var fingerprint, submitted, admitted, updated string
			if err := tx.QueryRowContext(ctx, `SELECT p.repository,CAST(o.head_sha AS TEXT),CAST(o.capability_fingerprint AS TEXT),CAST(o.updated_at AS TEXT),
 COALESCE((SELECT submitted_at FROM review_hosted_submission_evidence WHERE attempt_id=o.attempt_id),''),
 COALESCE((SELECT CAST(created_at AS TEXT) FROM review_execution_transitions WHERE attempt_id=o.attempt_id AND reason='admitted' ORDER BY revision LIMIT 1),'')
 FROM review_operations o JOIN projects p ON p.id=o.project_id WHERE o.id=?`, hold.OperationID).Scan(&run.Repository, &run.HeadSHA, &fingerprint, &updated, &submitted, &admitted); err != nil {
				return err
			}
			if fingerprint != capability.Fingerprint || !sha.MatchString(run.HeadSHA) {
				continue
			}
			var known bool
			if run.SentAt, known = attemptRecordedTime(submitted); !known {
				run.SentAt, known = attemptRecordedTime(admitted)
			}
			run.QuietSince = run.SentAt
			if !known {
				run.SentAt = time.Time{}
				if run.QuietSince, known = attemptRecordedTime(updated); !known {
					continue
				}
			}
			runs = append(runs, run)
		}
		return nil
	})
	return runs, err
}

// EndQuietHostedRun ends a damaged Hosted review that GitHub shows as done:
// its check ended at finishedAt, or no check runs (zero) long after the review
// was asked for. The caller has just read GitHub successfully.
func (e *Engine) EndQuietHostedRun(ctx context.Context, run UnreadableHostedRun, finishedAt, observedAt time.Time) (bool, error) {
	if finishedAt.IsZero() {
		if run.QuietSince.IsZero() || observedAt.Sub(run.QuietSince) < unreadableHostedLimit {
			return false, nil
		}
	} else if run.SentAt.IsZero() || finishedAt.Before(run.SentAt) || observedAt.Sub(finishedAt) < unreadableEndGrace {
		return false, nil
	}
	return e.endByItself(ctx, run.hold)
}

// endByItself ends the review unless its rows changed since they were read.
func (e *Engine) endByItself(ctx context.Context, hold RecordHold) (ended bool, err error) {
	err = e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		ended = false
		if e.reviewDriven(hold.OperationID) {
			return nil
		}
		holds, err := e.runningHolds(ctx, tx, hold.ProjectID, hold.PullNumber)
		if err != nil {
			return err
		}
		for _, current := range holds {
			if current.OperationID == hold.OperationID && current.Token == hold.Token {
				ended = true
				return e.endUnreadableReview(ctx, tx, recordFix{hold: current, action: fixEndedByItself})
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if ended {
		e.skippedRunning(hold.OperationID, false)
		// A request that was never sent is filed again with this report.
		e.noteSettled(hold, fmt.Sprintf("FireController could not read the records of a review of PR #%d that was running. That review is over, so it counts as ended without a result and no review was counted as used. Reviews of the PR go on. Nobody needs to do anything. ", hold.PullNumber))
		e.notifyOperation(hold.OperationID)
	}
	return ended, nil
}

var errHostedRecordUnreadable = core.Fail("storage_unavailable", "The records of the running Hosted review are damaged.", 500)

// recordUnreadableProcessExit frees the login of a CLI review whose records
// are damaged. It reports false when they read fine.
func (e *Engine) recordUnreadableProcessExit(ctx context.Context, tx *sql.Tx, project, attempt string, ended time.Time) (bool, error) {
	var operation string
	err := tx.QueryRowContext(ctx, `SELECT o.id FROM review_operations o WHERE o.project_id=? AND o.attempt_id=? AND o.channel='cli' LIMIT 1`, project, attempt).Scan(&operation)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	refusal, err := runningReviewRefusal(ctx, tx, project, operation)
	if err != nil || refusal == nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE review_execution_reservations SET execution_ended_at=? WHERE attempt_id=? AND action_class='cli' AND execution_ended_at=''`, ended.UTC().Format(time.RFC3339Nano), attempt); err != nil {
		return false, err
	}
	e.noteUnreadableOperation(ctx, tx, project, operation, refusal)
	return true, nil
}

func (h RecordHold) key() string {
	return fmt.Sprintf("%s/%d/%s/%s/%s", h.ProjectID, h.PullNumber, h.Record, h.Channel, h.OperationID)
}

const unreadableSweepInterval = 2 * time.Minute

// RunUnreadableSweep puts damage right that needs nobody, soon after it is
// known to be safe.
func (e *Engine) RunUnreadableSweep(ctx context.Context) {
	e.unreadableMu.Lock()
	e.sweepStarted = time.Now()
	e.unreadableMu.Unlock()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		e.settleUnreadable(ctx)
		timer.Reset(unreadableSweepInterval)
	}
}

func (e *Engine) settleUnreadable(ctx context.Context) {
	holds, err := e.RecordHolds(ctx, "")
	for _, hold := range holds {
		if !hold.settles {
			continue
		}
		var endErr error
		if hold.Record == recordRounds {
			endErr = e.settleRounds(ctx, hold)
		} else {
			_, endErr = e.endByItself(ctx, hold)
		}
		err = errors.Join(err, endErr)
	}
	if err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "Damaged review records not checked", "error", err)
	}
	e.reportUnreadable(ctx)
}

// RecordHolds lists every hold of one project, or of all of them.
func (e *Engine) RecordHolds(ctx context.Context, project string) ([]RecordHold, error) {
	var projects []string
	if project != "" {
		projects = []string{project}
	} else if err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		projects = nil
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT project_id FROM review_execution_config ORDER BY project_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			projects = append(projects, id)
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	var all []RecordHold
	for _, id := range projects {
		var holds []RecordHold
		if err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
			holds, err = e.collectRecordHolds(ctx, tx, id, 0, true)
			return err
		}); err != nil {
			return all, err
		}
		all = append(all, holds...)
	}
	return all, nil
}
