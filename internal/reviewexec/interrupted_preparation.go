package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	supervisorInterruptedReason = "supervisor_interrupted"
	// interruptedPreparationLimit bounds how often one request returns to the
	// queue, so preparation that keeps failing cannot repeat its free allowance
	// question forever. It counts across replaced source generations.
	interruptedPreparationLimit = 3
	// An adopted allowance question needs time for at least one reply check
	// before its own deadline; a later reply could not be used.
	interruptedReplyCheckMargin = time.Minute
)

// interruptedPreparationBackoff spaces an in-process return to the queue after
// a local overload, so the retry does not meet the same overload.
var interruptedPreparationBackoff = 15 * time.Second

// settleInterruptedPreparation applies the recovery rule to one attempt that
// stopped while preparing, or after admission but provably before its launch:
// nothing paid was sent, so the same request returns to the queue, or keeps
// watching the free question it already posted. It grants no allowance or
// admission; the next attempt repeats every check.
// False leaves the attempt for the terminal cancellation.
func (e *Engine) settleInterruptedPreparation(ctx context.Context, tx *sql.Tx, o Operation, a Attempt, stopped time.Time) (bool, error) {
	unlaunched, err := launchPending(ctx, tx, o, a)
	if err != nil {
		return false, err
	}
	preparing := o.State == "preparing" && o.AttemptID == a.ID && a.State == "preparing" && a.Revision == 1 && a.Anchor == nil && a.Intent == "" && a.ExternalID == ""
	if !preparing && !unlaunched || o.Revision == math.MaxInt64 {
		return false, nil
	}
	var evidence bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_execution_evidence WHERE attempt_id=?)`, a.ID).Scan(&evidence); err != nil || evidence {
		return false, err
	}
	usable, asked, err := interruptedAllowanceFacts(ctx, tx, o, a)
	if err != nil || !usable {
		return false, err
	}
	at, err := attemptRecordingStamp(ctx, tx, o, &a, stopped)
	if err != nil {
		return false, err
	}
	now := e.sampleExecutionTime().UTC()
	watch := false
	if !asked.IsZero() && preparing {
		generation, window, err := hostedReplyChain(ctx, tx, o.ID)
		if err != nil {
			return false, err
		}
		watch = generation < hostedReplyWaitGenerations && now.Add(interruptedReplyCheckMargin).Before(asked.Add(window))
	}
	if !watch {
		var interrupted int
		if err := tx.QueryRowContext(ctx, `WITH RECURSIVE lineage(id) AS (SELECT ? UNION SELECT p.intent_predecessor_id FROM review_operations p JOIN lineage l ON p.id=l.id WHERE p.intent_predecessor_id IS NOT NULL)
	 SELECT count(*) FROM lineage l JOIN review_execution_attempts a ON a.operation_id=l.id JOIN review_execution_transitions t ON t.attempt_id=a.id AND t.revision=a.revision
	 WHERE a.state='cancelled' AND t.reason=?`, o.ID, supervisorInterruptedReason).Scan(&interrupted); err != nil || interrupted >= interruptedPreparationLimit {
			return false, err
		}
	}
	state, reason := "cancelled", supervisorInterruptedReason
	if watch {
		state, reason = "held", HostedReplyWaitReason
	}
	a.State, a.Revision = state, a.Revision+1
	if _, err = tx.ExecContext(ctx, `UPDATE review_execution_attempts SET state=?,revision=? WHERE id=?`, state, a.Revision, a.ID); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE review_operations SET state=?,reason=?,revision=revision+1,updated_at=? WHERE id=?`, state, reason, at, o.ID); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM review_execution_reservations WHERE attempt_id=?`, a.ID); err != nil {
		return false, err
	}
	if err = e.transitionRow(ctx, tx, a, reason, at); err != nil {
		return false, err
	}
	if watch {
		// The wait runs from the question itself, not from this restart.
		if err = e.adoptHostedReplyCandidate(ctx, tx, hostedReplyCandidate{
			id: o.ID, project: o.ProjectID, attempt: a.ID, head: o.HeadSHA, fingerprint: o.CapabilityFingerprint,
			updated: asked.UTC().Format(time.RFC3339Nano), created: o.CreatedAt, pull: o.PullNumber,
		}, now, time.Time{}); err != nil {
			return false, err
		}
		if e.publishQueue != nil {
			if err = publishStoppedOperationNotice(ctx, tx, o, state, reason, false); err != nil {
				return false, err
			}
		}
	} else if _, err = tx.ExecContext(ctx, `UPDATE review_operations SET state='queued',reason='',attempt_id='' WHERE id=?`, o.ID); err != nil {
		return false, err
	}
	return true, core.AppendEvent(ctx, tx, core.Scope{ProjectID: o.ProjectID, PrincipalID: o.ActorID, WorkerID: o.WorkerID}, "review.operation_updated", o.ID, o.Revision+1, struct{}{})
}

// interruptedAllowanceFacts reports whether the retained allowance facts can be
// read, and when a still unanswered question was posted. Damaged facts are
// never read as absent: they may hide a provider effect.
func interruptedAllowanceFacts(ctx context.Context, tx *sql.Tx, o Operation, a Attempt) (bool, time.Time, error) {
	if o.Channel == "cli" {
		_, err := readCLIAllowanceRecord(ctx, tx, o, a)
		if err == nil || errors.Is(err, errAllowanceObservationAbsent) {
			return true, time.Time{}, nil
		}
		if interruptedAllowanceUnavailable(err) {
			err = nil
		}
		return false, time.Time{}, err
	}
	query, err := readHostedQuery(ctx, tx, a, o)
	var missing *core.Error
	if errors.As(err, &missing) && missing.Code == "not_found" {
		// Without a question there can be no answer or capture.
		var orphaned bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_preflight WHERE attempt_id=?) OR EXISTS(SELECT 1 FROM review_hosted_observations WHERE attempt_id=?)`, a.ID, a.ID).Scan(&orphaned)
		return err == nil && !orphaned, time.Time{}, err
	}
	if isStoredUnavailable(err, storedHostedQuery) {
		return false, time.Time{}, nil
	}
	if err != nil {
		return false, time.Time{}, err
	}
	_, err = readHostedAllowanceRecord(ctx, tx, o, a)
	if errors.Is(err, errAllowanceObservationAbsent) {
		if query.Comment == nil {
			return true, time.Time{}, nil
		}
		return true, query.Comment.CreatedAt, nil
	}
	if err != nil && interruptedAllowanceUnavailable(err) {
		return false, time.Time{}, nil
	}
	return err == nil, time.Time{}, err
}

// historicalInterruptedOperation restores local ownership for an attempt that
// an interruption detached before its launch, admitted or not. It is history
// only: it grants no allowance and never matches a possibly sent request.
func historicalInterruptedOperation(ctx context.Context, q EvidenceQuery, o Operation, a Attempt) (Operation, bool, error) {
	if a.State != "cancelled" || a.ID == o.AttemptID {
		return Operation{}, false, nil
	}
	var reason string
	if err := q.QueryRowContext(ctx, `SELECT reason FROM review_execution_transitions WHERE attempt_id=? AND revision=?`, a.ID, a.Revision).Scan(&reason); err != nil {
		return Operation{}, false, waitDependencyError(err)
	}
	if reason != supervisorInterruptedReason {
		return Operation{}, false, nil
	}
	if a.OperationID != o.ID || a.ProjectID != o.ProjectID || !validChannel(o.Channel) || a.ExternalID != "" {
		return Operation{}, false, waitUnavailable()
	}
	admitted := ""
	switch {
	case a.Revision == 2 && a.Anchor == nil && a.Intent == "":
	case a.Revision == 3 && a.Anchor != nil && o.Channel == "hosted" && a.Intent != "":
		admitted = "posting"
	case a.Revision == 3 && a.Anchor != nil && o.Channel == "cli" && a.Intent == "":
		admitted = "active"
	default:
		return Operation{}, false, waitUnavailable()
	}
	var started, ended string
	var count int
	var occupied bool
	err := q.QueryRowContext(ctx, `SELECT p.created_at,t.created_at,(SELECT count(*) FROM review_execution_transitions WHERE attempt_id=p.attempt_id),
 EXISTS(SELECT 1 FROM review_execution_reservations WHERE attempt_id=p.attempt_id) OR EXISTS(SELECT 1 FROM review_execution_evidence WHERE attempt_id=p.attempt_id)
 OR EXISTS(SELECT 1 FROM review_activity_evidence WHERE attempt_id=p.attempt_id) OR EXISTS(SELECT 1 FROM review_hosted_submission_evidence WHERE attempt_id=p.attempt_id)
 FROM review_execution_transitions p JOIN review_execution_transitions t ON t.attempt_id=p.attempt_id AND t.revision=?2
 WHERE p.attempt_id=?1 AND p.revision=1 AND p.state='preparing' AND p.reason='preparing' AND p.external_id=''
 AND t.state='cancelled' AND t.external_id=''
 AND (?3='' OR EXISTS(SELECT 1 FROM review_execution_transitions m WHERE m.attempt_id=?1 AND m.revision=2 AND m.state=?3 AND m.reason='admitted' AND m.external_id=''))`, a.ID, a.Revision, admitted).Scan(&started, &ended, &count, &occupied)
	if err != nil {
		return Operation{}, false, waitDependencyError(err)
	}
	start, startOK := attemptRecordedTime(started)
	end, endOK := attemptRecordedTime(ended)
	created, createdOK := attemptRecordedTime(o.CreatedAt)
	updated, updatedOK := attemptRecordedTime(o.UpdatedAt)
	if int64(count) != a.Revision || occupied || !startOK || !endOK || !createdOK || !updatedOK || start.Before(created) || end.Before(start) || end.After(updated) {
		return Operation{}, false, waitUnavailable()
	}
	o.AttemptID, o.State, o.Reason, o.Wait = a.ID, "cancelled", reason, nil
	return o, true, nil
}

// persistOutcome records one known result. Its bounded retries can all meet the
// same overload, so it tries again after a pause instead of stopping the daemon
// and every review it is running. The exact revision guard makes that safe.
func (e *Engine) persistOutcome(ctx context.Context, a Attempt, state, reason, externalID string, refusal ...*SourceRefusal) error {
	for try := 0; ; try++ {
		_, err := e.persistAdvance(a, state, reason, externalID, refusal...)
		var failure *core.Error
		if err == nil || try == interruptedPreparationLimit || !errors.As(err, &failure) {
			return err
		}
		if details, _ := failure.Details.(map[string]string); details["cause"] != "overloaded" {
			return err
		}
		timer := time.NewTimer(interruptedPreparationBackoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
}

// releaseOverloadedPreparation settles one unsent attempt whose local write
// was refused by load, instead of stopping the daemon and every review it is
// running. Only the worker that owned the attempt calls it, after its driver
// returned. Every other failure, or an attempt that may have been sent, keeps
// the original failure.
func (e *Engine) releaseOverloadedPreparation(ctx context.Context, a Attempt, cause, failure error) error {
	var refusal *core.Error
	if !errors.As(core.NormalizeStorageError(cause), &refusal) || refusal.Code != "overloaded" {
		return failure
	}
	timer := time.NewTimer(interruptedPreparationBackoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil // Startup settles the unsent attempt.
	case <-timer.C:
	}
	local, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := retryRunSelectionLocal(local, func() error {
		return core.NormalizeStorageError(e.recoverInterruptedSelected(local, nil, map[string]bool{a.ID: true}))
	}); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return failure
	}
	var settled Attempt
	if err := e.readAdmission(local, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		settled, err = readAttempt(ctx, tx, a.ProjectID, a.ID)
		return err
	}); err != nil || settled.Revision <= a.Revision || settled.State != "cancelled" && settled.State != "held" {
		if ctx.Err() != nil {
			return nil
		}
		return failure
	}
	return nil
}
