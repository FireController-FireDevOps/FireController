package reviewexec

import (
	"context"
	"database/sql"
	"time"
)

// RetainedCompletedHostedRequest is a historical ledger reference, not an
// attribution decision. A caller must still verify the indexed raw capture,
// original provider and posting actors, and exact source comment in the
// current complete observation before reasoning about a later reply.
type RetainedCompletedHostedRequest struct {
	ProjectID, OperationID, AttemptID, EvidenceID string
	Provider, Account, CapabilityFingerprint      string
	Anchor                                        Anchor
	TriggerCommentID                              int64
	CaptureID, CaptureSHA256                      string
	CaptureBytes                                  int64
	FinishedAt                                    time.Time
}

// completedHostedRequestLink projects identity only from an already retained
// completed operation, attempt, and immutable capture record. It is not a
// history lookup and does not accept provider replies or change review credit.
func completedHostedRequestLink(a Attempt, o Operation, e ReviewEvidence) (RetainedCompletedHostedRequest, bool) {
	if a.State != "completed" || o.State != "completed" ||
		a.ProjectID != o.ProjectID || a.OperationID != o.ID || o.AttemptID != a.ID ||
		e.ProjectID != a.ProjectID || e.OperationID != o.ID || e.AttemptID != a.ID ||
		!hostedObservationID(e.ID, "review_evidence_") ||
		!identifier.MatchString(a.ProjectID) || !identifier.MatchString(a.Provider) || !identifier.MatchString(a.Account) ||
		e.CapabilityFingerprint != o.CapabilityFingerprint || !hash.MatchString(o.CapabilityFingerprint) ||
		a.Anchor == nil || *a.Anchor != e.Anchor || e.Anchor != e.Capture.ExpectedAnchor ||
		o.HeadSHA != e.Anchor.CandidateSHA || o.PullNumber != e.Anchor.PullNumber ||
		!e.Capture.Review.Complete || e.Capture.Review.Outcome != "completed" ||
		validateReviewEvidence(e.Capture) != nil || validateHostedEvidenceIdentity(a, o, e.Capture) != nil {
		return RetainedCompletedHostedRequest{}, false
	}
	finished, err := time.Parse(time.RFC3339Nano, e.Capture.FinishedAt)
	recorded, recordErr := time.Parse(time.RFC3339Nano, e.RecordedAt)
	if err != nil || recordErr != nil || finished.IsZero() || recorded.IsZero() {
		return RetainedCompletedHostedRequest{}, false
	}
	return RetainedCompletedHostedRequest{
		ProjectID: a.ProjectID, OperationID: o.ID, AttemptID: a.ID, EvidenceID: e.ID,
		Provider: a.Provider, Account: a.Account, CapabilityFingerprint: e.CapabilityFingerprint,
		Anchor: e.Anchor, TriggerCommentID: e.Capture.Hosted.TriggerCommentID,
		CaptureID: e.Capture.CaptureID, CaptureSHA256: e.Capture.CaptureSHA256,
		CaptureBytes: e.Capture.CaptureBytes, FinishedAt: finished,
	}, true
}

// ReadCompletedHostedRequestLink returns a bounded existing native history
// reference by exact attempt and provider comment IDs. It cannot discover
// which request a provider reply answered, or authorize any review action.
// A caller must already have the original exact attempt ID from retained source.
func (e *Engine) ReadCompletedHostedRequestLink(ctx context.Context, project, capabilityID, attemptID string, repositoryID, pullNumber, triggerCommentID int64) (RetainedCompletedHostedRequest, bool, error) {
	if repositoryID <= 0 || pullNumber <= 0 || triggerCommentID <= 0 {
		return RetainedCompletedHostedRequest{}, false, invalid()
	}
	recovery, err := e.ReadHostedRecovery(ctx, project, attemptID, capabilityID)
	if err != nil {
		return RetainedCompletedHostedRequest{}, false, err
	}
	if recovery.Attempt.State != "completed" || recovery.Operation.State != "completed" ||
		recovery.Attempt.Anchor == nil || recovery.Attempt.Anchor.RepositoryID != repositoryID ||
		recovery.Attempt.Anchor.PullNumber != pullNumber || recovery.EvidenceID == "" {
		return RetainedCompletedHostedRequest{}, false, nil
	}
	var link RetainedCompletedHostedRequest
	var found bool
	err = e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		a, o, err := readHostedPostingAttempt(ctx, tx, project, attemptID)
		if err != nil {
			return err
		}
		// Both reads refer to the same retained native operation and admission.
		// A changed identity leaves no history reference.
		if a.Revision != recovery.Attempt.Revision || o.Revision != recovery.Operation.Revision ||
			a.ExternalID != recovery.Attempt.ExternalID || a.Anchor == nil || *a.Anchor != *recovery.Attempt.Anchor ||
			a.Provider != recovery.Attempt.Provider || a.Account != recovery.Attempt.Account ||
			o.CapabilityFingerprint != recovery.Operation.CapabilityFingerprint {
			return hostedRecoveryUnavailable()
		}
		var terminalState, terminalExternalID, terminalStamp string
		if err := tx.QueryRowContext(ctx, `SELECT state,external_id,created_at FROM review_execution_transitions WHERE attempt_id=? AND revision=?`, a.ID, a.Revision).Scan(&terminalState, &terminalExternalID, &terminalStamp); err != nil {
			return err
		}
		terminalAt, valid := hostedObservationTime(terminalStamp)
		if !valid || terminalState != "completed" || terminalExternalID != a.ExternalID {
			return hostedRecoveryUnavailable()
		}
		id, err := readHostedRecoveryEvidence(ctx, tx, a, o)
		if err != nil {
			return err
		}
		if id == "" || id != recovery.EvidenceID {
			return hostedRecoveryUnavailable()
		}
		evidence, _, err := loadReviewAdjudication(ctx, tx, project, id)
		if err != nil {
			return err
		}
		link, found = completedHostedRequestLink(a, o, evidence)
		if found && (link.TriggerCommentID != triggerCommentID || link.FinishedAt.After(terminalAt)) {
			link, found = RetainedCompletedHostedRequest{}, false
		}
		return nil
	})
	if err != nil {
		return RetainedCompletedHostedRequest{}, false, err
	}
	return link, found, nil
}
