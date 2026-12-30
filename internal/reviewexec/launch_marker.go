package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// launchPendingReason marks an admitted operation whose paid request has not
// been sent. Admission writes it, and BeginLaunch clears it in its own commit
// immediately before the driver acts. While it is there, nothing paid left this
// process; once it is gone, the request counts as possibly sent. Rows from
// earlier releases never carry it, so they always count as possibly sent.
// It is a local fact for recovery only: every reader sees an empty reason.
const launchPendingReason = "launch_pending"

// LaunchUnrecordedReason is a driver's answer when load or its time limit kept
// BeginLaunch from recording the launch. It is never stored: the supervisor
// returns the unsent request to its queue.
const LaunchUnrecordedReason = "launch_unrecorded"

// LaunchRefusal names a failed BeginLaunch, or is empty for a real refusal.
func LaunchRefusal(ctx context.Context, err error) string {
	var failure *core.Error
	if ctx.Err() != nil || errors.As(err, &failure) && failure.Code == "overloaded" {
		return LaunchUnrecordedReason
	}
	return ""
}

// VisibleOperationReason hides the local launch marker from a stored reason.
func VisibleOperationReason(reason string) string {
	if reason == launchPendingReason {
		return ""
	}
	return reason
}

// BeginLaunch records that the admitted attempt's paid request is about to be
// sent. The driver calls it last and sends only after nil: any error means the
// request must not be sent, whether or not the record was committed.
func (e *Engine) BeginLaunch(ctx context.Context, attempt Attempt) error {
	return retryRunSelectionLocal(ctx, func() error {
		started, err := e.store.BackgroundWriteCommitStarted(ctx, func(ctx context.Context, tx *sql.Tx) error {
			channel := "hosted"
			if attempt.State == "active" {
				channel = "cli"
			}
			// A hold set while this write waited still stops the launch.
			if err := requireReviewDispatch(ctx, tx, attempt.ProjectID, channel); err != nil {
				return err
			}
			return moveLaunchMarker(ctx, tx, attempt, launchPendingReason, "")
		})
		if err == nil {
			err = ctx.Err()
		}
		if err != nil && started {
			_ = e.RetractLaunch(attempt)
		}
		return core.NormalizeStorageError(err)
	})
}

// RetractLaunch puts the marker back for an attempt whose driver has proof that
// its request was never sent. If it fails, the request stays possibly sent.
func (e *Engine) RetractLaunch(attempt Attempt) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return retryRunSelectionLocal(ctx, func() error {
		return core.NormalizeStorageError(e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			var reason string
			if err := tx.QueryRowContext(ctx, `SELECT reason FROM review_operations WHERE project_id=? AND id=?`, attempt.ProjectID, attempt.OperationID).Scan(&reason); err != nil {
				return err
			}
			if VisibleOperationReason(reason) != "" {
				return conflict()
			}
			return moveLaunchMarker(ctx, tx, attempt, reason, launchPendingReason)
		}))
	})
}

func moveLaunchMarker(ctx context.Context, tx *sql.Tx, a Attempt, from, to string) error {
	if a.Revision != 2 || a.ExternalID != "" || a.State != "posting" && a.State != "active" {
		return conflict()
	}
	changed, err := tx.ExecContext(ctx, `UPDATE review_operations SET reason=? WHERE project_id=? AND id=? AND attempt_id=? AND state=? AND reason=?
 AND EXISTS(SELECT 1 FROM review_execution_attempts a JOIN review_execution_reservations r ON r.attempt_id=a.id
  WHERE a.id=review_operations.attempt_id AND a.operation_id=review_operations.id AND a.state=review_operations.state AND a.revision=2 AND a.external_id='' AND r.execution_ended_at='')`,
		to, a.ProjectID, a.OperationID, a.ID, a.State, from)
	if err != nil {
		return err
	}
	if n, err := changed.RowsAffected(); err != nil || n != 1 {
		if err != nil {
			return err
		}
		return conflict()
	}
	return nil
}

// launchPending reports whether an admitted attempt provably never sent its
// paid request. Any retained trace of a launch outweighs the marker.
func launchPending(ctx context.Context, q EvidenceQuery, o Operation, a Attempt) (bool, error) {
	if o.State != a.State || o.AttemptID != a.ID || a.Revision != 2 || a.Anchor == nil || a.ExternalID != "" ||
		(o.Channel != "hosted" || a.State != "posting") && (o.Channel != "cli" || a.State != "active") {
		return false, nil
	}
	var pending bool
	err := q.QueryRowContext(ctx, `SELECT reason=?2
 AND NOT EXISTS(SELECT 1 FROM review_execution_evidence WHERE attempt_id=?1)
 AND NOT EXISTS(SELECT 1 FROM review_activity_evidence WHERE attempt_id=?1)
 AND NOT EXISTS(SELECT 1 FROM review_hosted_submission_evidence WHERE attempt_id=?1)
 FROM review_operations WHERE id=?3`, a.ID, launchPendingReason, o.ID).Scan(&pending)
	return pending, err
}

// stoppedBeforeLaunch rereads the marker after a stop ended a dispatch. An
// unreadable answer keeps the ordinary result.
func (e *Engine) stoppedBeforeLaunch(project string, a Attempt) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pending := false
	err := retryRunSelectionLocal(ctx, func() error {
		return core.NormalizeStorageError(e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
			current, err := readAttempt(ctx, tx, project, a.ID)
			if err != nil {
				return err
			}
			o, err := readOperationIdentity(ctx, tx, project, a.OperationID)
			if err != nil {
				return err
			}
			pending, err = launchPending(ctx, tx, o, current)
			return err
		}))
	})
	return err == nil && pending
}
