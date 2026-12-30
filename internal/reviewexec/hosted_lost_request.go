package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// HostedRequestLostReason ends a review request whose comment never reached the
// PR: the connection failed while it was being posted, and complete readings of
// the PR over more than ten minutes did not find it. Nothing was asked of CodeRabbit, so it is
// an ordinary fault stop: the reservation is released, and automatic scheduling
// asks again on the fault retry schedule before anyone is alerted.
const HostedRequestLostReason = "hosted_request_lost"

// GitHub can show a new comment late, and a request can still land just after
// its connection failed. So a reading counts only hostedLostRequestSettle after
// the stop, and the request is lost only once a reading hostedLostRequestWait
// after the first still misses it. Recovery keeps reading in between and adopts
// the comment if it shows up. Asking again too soon would pay for the review
// twice, which costs more than this rare wait.
const (
	hostedLostRequestSettle = time.Minute
	hostedLostRequestWait   = 10 * time.Minute
)

// ReleaseLostHosted takes one fresh, complete reading of the PR that did not
// contain the attempt's exact comment. It reports whether that settled the
// attempt. The trusted observer is its only caller. The first reading is kept in
// memory: a restart only starts the wait again.
func (e *Engine) ReleaseLostHosted(ctx context.Context, project, attemptID string, revision int64, observed time.Time) (bool, error) {
	if ctx == nil || e == nil || e.store == nil || observed.IsZero() {
		return false, invalid()
	}
	var stopped time.Time
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var recorded string
		if err := tx.QueryRowContext(ctx, `SELECT t.created_at FROM review_execution_transitions t JOIN review_execution_attempts a ON a.id=t.attempt_id WHERE a.project_id=? AND t.attempt_id=? AND t.revision=? AND t.state='uncertain' AND t.external_id=''`, project, attemptID, revision).Scan(&recorded); errors.Is(err, sql.ErrNoRows) {
			return conflict()
		} else if err != nil {
			return err
		}
		at, valid := attemptRecordedTime(recorded)
		if !valid {
			return hostedRecoveryUnavailable()
		}
		stopped = at
		return nil
	})
	if err != nil {
		return false, err
	}
	if observed.Before(stopped.Add(hostedLostRequestSettle)) {
		return false, nil
	}
	e.hostedObserverMu.Lock()
	if e.hostedLostReadings == nil {
		e.hostedLostReadings = map[string]time.Time{}
	}
	first, seen := e.hostedLostReadings[attemptID]
	if !seen {
		e.hostedLostReadings[attemptID] = observed
	}
	e.hostedObserverMu.Unlock()
	if !seen || observed.Before(first.Add(hostedLostRequestWait)) {
		return false, nil
	}
	_, err = e.advanceGuarded(ctx, project, attemptID, revision, "failed", HostedRequestLostReason, "", nil, func(ctx context.Context, tx *sql.Tx, a Attempt, o Operation) error {
		if a.State != "uncertain" || a.ExternalID != "" || o.State != a.State || o.AttemptID != a.ID || o.Channel != "hosted" {
			return conflict()
		}
		if _, _, err := readHostedPostingAttempt(ctx, tx, project, a.ID); err != nil {
			return err
		}
		// Any trace of an accepted request outweighs its missing comment.
		var traced bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_execution_evidence WHERE attempt_id=?1)
 OR EXISTS(SELECT 1 FROM review_activity_evidence WHERE attempt_id=?1)
 OR EXISTS(SELECT 1 FROM review_hosted_submission_evidence WHERE attempt_id=?1)
 OR EXISTS(SELECT 1 FROM review_execution_transitions WHERE attempt_id=?1 AND external_id<>'')`, a.ID).Scan(&traced); err != nil {
			return err
		}
		if traced {
			return conflict()
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	e.ForgetLostHosted(attemptID)
	return true, nil
}

// ForgetLostHosted drops an earlier reading once the comment is found.
func (e *Engine) ForgetLostHosted(attemptID string) {
	e.hostedObserverMu.Lock()
	defer e.hostedObserverMu.Unlock()
	delete(e.hostedLostReadings, attemptID)
}
