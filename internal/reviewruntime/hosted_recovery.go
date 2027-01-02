package reviewruntime

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// HostedRecoveryReader deliberately excludes posting and allowance methods.
// Recovery observes an already admitted action; it cannot start another review.
type HostedRecoveryReader interface {
	Repository(context.Context, int64) (reviewprovider.Repository, error)
	ObserveHosted(context.Context, string, int64) (reviewprovider.HostedPublicationSnapshot, error)
}

type hostedOriginalCheckReader interface {
	ObserveHostedActivity(context.Context, string, string, reviewprovider.HostedActivitySelector) (reviewprovider.HostedActivity, error)
}

type hostedOriginalCheckCommentReader interface {
	IssueComments(context.Context, string, int64) ([]reviewprovider.IssueComment, error)
}

func hostedRecoveryRetryAfter(err error, now time.Time) int64 {
	var failure *reviewprovider.Error
	if errors.As(err, &failure) && failure != nil {
		retry := max(0, failure.RetryAfterSeconds)
		if failure.RetryTiming.State == "proven" {
			if remaining := failure.RetryTiming.NotBefore.Sub(now); remaining > 0 {
				seconds := int64(remaining / time.Second)
				if remaining%time.Second != 0 {
					seconds++
				}
				retry = max(retry, seconds)
			}
		}
		return retry
	}
	return 0
}

func hostedOriginalCheck(ctx context.Context, reader HostedRecoveryReader, repository string, anchor reviewexec.Anchor, trigger reviewprovider.HostedTriggerRecovery, selector reviewprovider.HostedActivitySelector) (reviewprovider.HostedActivity, int64, error) {
	checks, ok := reader.(hostedOriginalCheckReader)
	if !ok || selector.Mode != "check_run" || trigger.State != "adopted" || trigger.CommentID <= 0 || trigger.CreatedAt.IsZero() {
		return reviewprovider.HostedActivity{}, 0, nil
	}
	selector.TriggerAt = trigger.CreatedAt
	if selector.CheckID != 0 {
		// The command window admits a new identity; it cannot revoke the
		// already-bound check's exact diagnostic observation.
		selector.StartedBefore = time.Time{}
	}
	// Share one optional budget between the activity and its attribution read.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	got, err := checks.ObserveHostedActivity(ctx, repository, anchor.CandidateSHA, selector)
	if err != nil {
		return reviewprovider.HostedActivity{}, hostedRecoveryRetryAfter(err, time.Now()), optionalHostedObserverFailure(err)
	}
	if got.SourceID <= 0 || selector.CheckID != 0 && got.SourceID != selector.CheckID || got.StartedAt.Before(trigger.CreatedAt) || got.StartedAt.After(got.ObservedAt) || !selector.StartedBefore.IsZero() && !got.StartedAt.Before(selector.StartedBefore) || got.State != "active" && got.State != "idle" {
		return reviewprovider.HostedActivity{}, 0, nil
	}
	if got.State == "idle" && (got.CompletedAt.IsZero() || got.CompletedAt.Before(got.StartedAt) || got.CompletedAt.After(got.ObservedAt)) {
		return reviewprovider.HostedActivity{}, 0, nil
	}
	if selector.CheckID == 0 {
		// A competing command may have been posted after the publication
		// snapshot but before the candidate check. Do not bind a previously
		// unbound source without a post-activity command window.
		history, ok := reader.(hostedOriginalCheckCommentReader)
		if !ok || ctx.Err() != nil {
			return reviewprovider.HostedActivity{}, 0, nil
		}
		comments, err := history.IssueComments(ctx, repository, anchor.PullNumber)
		if err != nil {
			return reviewprovider.HostedActivity{}, hostedRecoveryRetryAfter(err, time.Now()), optionalHostedObserverFailure(err)
		}
		if ctx.Err() != nil {
			return reviewprovider.HostedActivity{}, 0, nil
		}
		var triggerPresent bool
		for _, comment := range comments {
			if comment.ID == trigger.CommentID && comment.CreatedAt.Equal(trigger.CreatedAt) {
				triggerPresent = true
				break
			}
		}
		before := hostedOriginalCheckBefore(comments, trigger)
		if !triggerPresent || !before.IsZero() && !got.StartedAt.Before(before) || hostedOriginalCheckHasAmbiguousEdit(comments, trigger, got.StartedAt) {
			return reviewprovider.HostedActivity{}, 0, nil
		}
	}
	return got, 0, nil
}

// A current body is not proof of the text a competing comment had when
// the check started. An edit can introduce a command during attribution, or
// remove a command after the check has already started.
func hostedOriginalCheckHasAmbiguousEdit(comments []reviewprovider.IssueComment, trigger reviewprovider.HostedTriggerRecovery, startedAt time.Time) bool {
	for _, comment := range comments {
		if comment.ID != trigger.CommentID && !comment.CreatedAt.After(startedAt) &&
			comment.UpdatedAt.After(comment.CreatedAt) && !comment.UpdatedAt.Before(trigger.CreatedAt) {
			return true
		}
	}
	return false
}

// Later explicit review commands bound attribution of an as-yet-unbound
// check. A same-timestamp command has no provable ordering.
func hostedOriginalCheckBefore(comments []reviewprovider.IssueComment, trigger reviewprovider.HostedTriggerRecovery) time.Time {
	var before time.Time
	for _, comment := range comments {
		if comment.ID == trigger.CommentID || comment.CreatedAt.Before(trigger.CreatedAt) {
			continue
		}
		if !reviewprovider.HasVisibleHostedReviewCommand(comment.Body) {
			continue
		}
		if before.IsZero() || comment.CreatedAt.Before(before) {
			before = comment.CreatedAt
		}
	}
	return before
}

// RecoveredHosted reports one bounded recovery pass, not policy sufficiency or
// finalization. Pending findings remain pending after execution completes.
type RecoveredHosted struct {
	State                   string `json:"state"`
	Reason                  string `json:"reason"`
	EvidenceID              string `json:"evidence_id,omitempty"`
	TriggerCommentID        int64  `json:"trigger_comment_id,omitempty"`
	retryAfterSeconds       int64
	optionalObserverFailure error
}

// RecoverHosted observes exactly one retained attempt through its original
// operator capability. It journals source before adoption, publishes complete
// evidence before settlement, and can resume those local steps after failure.
// The caller owns scheduling; this function does not poll, repost or spend.
func RecoverHosted(ctx context.Context, reader HostedRecoveryReader, captures *HostedCaptureStore, engine *reviewexec.Engine, project, attemptID, capabilityID string, postingActor, providerActor reviewprovider.Author, selectors ...reviewprovider.HostedActivitySelector) (RecoveredHosted, error) {
	return observeHostedAttempt(ctx, reader, captures, engine, project, attemptID, capabilityID, postingActor, providerActor, true, selectors...)
}

// A live driver leaves terminal settlement to its supervising journal owner.
// Restart recovery uses the identical observation and publication path, then
// settles itself because no live supervisor owns that interrupted dispatch.
func observeHostedAttempt(ctx context.Context, reader HostedRecoveryReader, captures *HostedCaptureStore, engine *reviewexec.Engine, project, attemptID, capabilityID string, postingActor, providerActor reviewprovider.Author, settle bool, selectors ...reviewprovider.HostedActivitySelector) (result RecoveredHosted, failure error) {
	if ctx == nil || reader == nil || captures == nil || engine == nil {
		return RecoveredHosted{}, core.Fail("validation_failed", "Use the configured hosted recovery capability.", 400)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	bound, err := engine.ReadHostedRecovery(ctx, project, attemptID, capabilityID)
	if err != nil {
		return RecoveredHosted{}, err
	}
	attempt := bound.Attempt
	result = RecoveredHosted{State: attempt.State, Reason: "observation_pending", EvidenceID: bound.EvidenceID}
	if attempt.State == "completed" {
		result.Reason = "already_completed"
		return result, nil
	}
	if attempt.State == "rate_limited" || attempt.State == "failed" && bound.Operation.Reason == "hosted_review_skipped" {
		result.Reason = bound.Operation.Reason
		return result, nil
	}
	check := engine.BeginHostedObserver(capabilityID, project, attempt.OperationID, attempt.ID)
	var sourceAt time.Time
	defer func() {
		reason := hostedRecoveryObserverReason(result.Reason, failure)
		engine.FinishHostedObserver(check, time.Now().UTC(), sourceAt, reason, result.observerFailure(reason, failure))
	}()
	if !settle && attempt.State != "active" {
		result.Reason = "trigger_recording_pending"
		return result, core.Fail("review_conflict", "The live hosted trigger has not been recorded by its supervisor.", 409)
	}
	finish := func(evidenceID string) (RecoveredHosted, error) {
		result.EvidenceID = evidenceID
		if _, err := engine.PublishEvidence(ctx, project, evidenceID, nil); err != nil {
			var failure *core.Error
			if !errors.As(err, &failure) || failure.Code != "review_projection_missing" {
				result.Reason = "publication_pending"
				return result, err
			}
			// Current metadata may have been explicitly retired since dispatch.
			// The immutable ledger still proves execution; do not invent PR facts
			// or retain its reservation solely to populate the browser projection.
		}
		if !settle {
			result.State, result.Reason = "completed", "hosted_evidence_observed"
			return result, nil
		}
		next, err := engine.Advance(ctx, project, attempt.ID, attempt.Revision, "completed", "hosted_evidence_recovered", attempt.ExternalID)
		if err != nil {
			result.Reason = "settlement_pending"
			return result, err
		}
		result.State, result.Reason = next.State, "hosted_evidence_recovered"
		return result, nil
	}
	// A retained final capture is authoritative. Do not collect a new artifact
	// that could conflict with the single final slot after a lost local response.
	if bound.EvidenceID != "" {
		return finish(bound.EvidenceID)
	}
	observations, err := engine.ReadHostedObservations(ctx, project, attempt.ID)
	if err != nil {
		result.Reason = "observation_unavailable"
		return result, err
	}
	anchor := *attempt.Anchor
	intent := reviewprovider.HostedTriggerIntent{OperationID: attempt.OperationID, AttemptID: attempt.ID, HeadSHA: anchor.CandidateSHA}
	finishedUnproven := attempt.State == "uncertain" && bound.Operation.Reason == "hosted_finished_inventory_unproven"
	// A decoder repair can make the latest original source complete. Prove it
	// before fetching mutable provider summaries that may have been edited since
	// the actual review. Never search past a newer incomplete or invalid record.
	if finishedUnproven && len(observations) > 0 && observations[len(observations)-1].Input.Kind == "" {
		in := observations[len(observations)-1].Input
		record, err := captures.Read(ctx, attempt.ID, CaptureReference{ID: in.CaptureID, SHA256: in.CaptureSHA256, Bytes: in.CaptureBytes})
		if err != nil {
			result.Reason = "observation_unavailable"
			return result, err
		}
		if record.RepositoryID != anchor.RepositoryID || record.Repository != anchor.Repository || record.PullNumber != anchor.PullNumber || record.Intent != intent || !record.EarliestPosting.Equal(bound.EarliestPosting) || record.PostingActor.ID != postingActor.ID || record.PostingActor.Kind != postingActor.Kind || record.ProviderActor.ID != providerActor.ID || record.ProviderActor.Kind != providerActor.Kind || in.StartedAt != record.StartedAt.Format(time.RFC3339Nano) || in.FinishedAt != record.FinishedAt.Format(time.RFC3339Nano) || in.ObservedAt != record.Snapshot.ObservedAt.Format(time.RFC3339Nano) {
			result.Reason = "observation_unavailable"
			return result, captureError("capture_unavailable")
		}
		trigger, err := reviewprovider.RecoverHostedTrigger(record.Snapshot.IssueComments, record.Snapshot.Complete, intent, record.PostingActor, record.EarliestPosting, record.Snapshot.ObservedAt)
		if err != nil {
			result.Reason = "observation_unavailable"
			return result, err
		}
		if trigger.State == "adopted" {
			if attempt.ExternalID != strconv.FormatInt(trigger.CommentID, 10) {
				result.Reason = "trigger_identity_changed"
				return result, nil
			}
			captured, err := RetainHosted(ctx, captures, engine, attempt, record)
			if err != nil {
				result.Reason = captured.Reason
				return result, err
			}
			if captured.Complete {
				result.TriggerCommentID = trigger.CommentID
				return finish(captured.Receipt.ID)
			}
		}
	}
	// A full journal cannot retain another response. Stop before external reads
	// or artifact creation; an existing final capture above still settles offline.
	if len(observations) >= 200 {
		result.State, result.Reason = "uncertain", "hosted_observation_capacity"
		if settle && attempt.State != "uncertain" {
			_, err = engine.Advance(ctx, project, attempt.ID, attempt.Revision, "uncertain", result.Reason, attempt.ExternalID)
		}
		return result, err
	}
	repository, err := reader.Repository(ctx, anchor.RepositoryID)
	if err != nil {
		result.Reason = "source_unavailable"
		return result, err
	}
	if repository.ID != anchor.RepositoryID {
		result.Reason = "repository_changed"
		return result, nil
	}
	started := time.Now().UTC()
	snapshot, err := reader.ObserveHosted(ctx, repository.FullName, anchor.PullNumber)
	finished := time.Now().UTC()
	if err != nil || !snapshot.Complete {
		result.Reason = "observation_incomplete"
		return result, err
	}
	record := HostedCaptureRecord{RepositoryID: anchor.RepositoryID, Repository: anchor.Repository, PullNumber: anchor.PullNumber, Intent: intent, PostingActor: postingActor, ProviderActor: providerActor, EarliestPosting: bound.EarliestPosting, StartedAt: started, FinishedAt: finished, Snapshot: snapshot}
	// Reuse immutable raw source when only our collection timestamps changed.
	// A healthy wait must not spend the finite journal on identical responses.
	record, err = reuseHostedCompletionObservation(ctx, captures, attempt, observations, record)
	if err != nil {
		result.Reason = "observation_unavailable"
		return result, err
	}
	_, retained, err := retainHostedObservation(ctx, captures, engine, attempt, record)
	if err != nil {
		result.Reason = "observation_unavailable"
		return result, err
	}
	// Claim fresh source only after its capture and journal references validate.
	// Reused immutable source still proves a fresh check, not provider activity.
	sourceAt = snapshot.ObservedAt
	trigger, err := reviewprovider.RecoverHostedTrigger(retained.Snapshot.IssueComments, true, intent, retained.PostingActor, retained.EarliestPosting, retained.Snapshot.ObservedAt)
	if err != nil || trigger.State != "adopted" {
		result.Reason = trigger.Reason
		return result, err
	}
	result.TriggerCommentID = trigger.CommentID
	externalID := strconv.FormatInt(trigger.CommentID, 10)
	if attempt.ExternalID != "" && attempt.ExternalID != externalID {
		result.Reason = "trigger_identity_changed"
		return result, nil
	}
	// A finished reply or attributed publication with unproven inventory is
	// already attached to this exact trigger. Keep observing without bouncing its
	// durable uncertainty to active on every pass; later supported evidence can
	// complete it from uncertain.
	if attempt.State == "posting" || attempt.State == "uncertain" && !finishedUnproven {
		attempt, err = engine.Advance(ctx, project, attempt.ID, attempt.Revision, "active", "trigger_recovered", externalID)
		if err != nil {
			result.Reason = "trigger_recording_pending"
			return result, err
		}
		result.State = attempt.State
	}
	if bound.SubmissionAt == "" {
		// Optional diagnostics do not stop capture or change scheduling.
		_ = engine.RecordHostedSubmissionEvidence(ctx, project, attempt.ID, anchor, trigger, retained.Snapshot.ObservedAt)
	}
	captured, err := retainHostedWithHistory(ctx, captures, engine, attempt, retained, capabilityID)
	if err != nil || !captured.Complete {
		result.Reason = captured.Reason
		// Optional original-head diagnostics cannot settle review work or turn a
		// local observation into proof that CodeRabbit is still running.
		if len(selectors) == 1 && err == nil && !captured.publicationFinished {
			selector := selectors[0]
			selector.CheckID = engine.HostedObserverOriginalCheckID(check)
			if mayObserveOriginalHostedCheck(captured.Reason, selector.CheckID) {
				if selector.CheckID == 0 {
					selector.StartedBefore = hostedOriginalCheckBefore(snapshot.IssueComments, trigger)
				}
				activity, retryAfter, optionalFailure := hostedOriginalCheck(ctx, reader, repository.FullName, anchor, trigger, selector)
				result.retryAfterSeconds = retryAfter
				result.optionalObserverFailure = optionalFailure
				engine.RecordHostedObserverCheckActivity(check, activity)
			}
		}
		if err == nil && captured.rejectionState != "" {
			result.State = captured.rejectionState
			if settle {
				_, err = engine.Advance(ctx, project, attempt.ID, attempt.Revision, result.State, result.Reason, externalID)
			}
			return result, err
		}
		if err == nil && (captured.Reason == "hosted_finished_inventory_unproven" || captured.publicationFinished) {
			result.State, result.Reason = "uncertain", "hosted_finished_inventory_unproven"
			if settle && !finishedUnproven {
				_, err = engine.Advance(ctx, project, attempt.ID, attempt.Revision, "uncertain", result.Reason, externalID)
			}
		}
		return result, err
	}
	return finish(captured.Receipt.ID)
}

func mayObserveOriginalHostedCheck(reason string, boundCheckID int64) bool {
	return reason == "publication_not_proven" || reason == "attribution_window_closed" && boundCheckID > 0
}

// Diagnostic classification does not change execution or retry semantics.
func hostedRecoveryObserverReason(reason string, failure error) string {
	if reason == "" && failure != nil {
		return "observation_unavailable"
	}
	return reason
}

func hostedObserverFailure(reason string, failure error) error {
	if failure == nil && reason == "observation_incomplete" {
		return &reviewprovider.Error{Code: "provider_invalid_response"}
	}
	return failure
}

// Keep the optional observer diagnostic separate from settlement and retain no
// upstream detail in the result shared with the scheduler.
func optionalHostedObserverFailure(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	var failure *reviewprovider.Error
	if errors.As(err, &failure) && failure != nil {
		switch failure.Code {
		case "provider_rate_limited", "provider_unauthorized", "provider_not_found", "provider_invalid_response", "provider_unavailable":
			return &reviewprovider.Error{Code: failure.Code}
		}
	}
	return &reviewprovider.Error{Code: "provider_unavailable"}
}

func (result RecoveredHosted) observerFailure(reason string, failure error) error {
	if failure == nil && result.optionalObserverFailure != nil {
		return result.optionalObserverFailure
	}
	return hostedObserverFailure(reason, failure)
}
