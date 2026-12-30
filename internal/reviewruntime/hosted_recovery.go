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

// hostedCheckReader is the optional read of CodeRabbit's own check run (or
// commit status) on the head. The driver binds the capability's progress
// surface; readers without it simply skip this display signal.
type hostedCheckReader interface {
	ObserveHostedCheck(context.Context, string, string, time.Time, time.Time, int64) (reviewprovider.HostedActivity, error)
}

// observedHostedCheck is what one pass proved about the review's own check.
type observedHostedCheck struct {
	running, stopped bool
	// ended means a newer imported review settled the attempt.
	ended bool
	// finishedAt is set once an earlier pass had already seen the check end,
	// so this pass's source read came after it.
	finishedAt time.Time
}

// observeHostedCheck binds a progress or stop observation to the original
// trigger. A missing or ambiguous read cannot settle the attempt.
func observeHostedCheck(ctx context.Context, reader HostedRecoveryReader, engine *reviewexec.Engine, project string, attempt reviewexec.Attempt, repository string, trigger reviewprovider.HostedTriggerRecovery, settle bool) (seen observedHostedCheck) {
	checks, ok := reader.(hostedCheckReader)
	if !ok || trigger.CreatedAt.IsZero() || attempt.Anchor == nil {
		return observedHostedCheck{}
	}
	prior, err := engine.ReadHostedAttemptActivity(ctx, project, attempt)
	if err != nil {
		return observedHostedCheck{}
	}
	var checkID int64
	if prior != nil {
		checkID = prior.CheckRunID
	}
	var startedBefore time.Time
	if checkID == 0 {
		publications, err := engine.NewerHostedPublications(ctx, attempt, trigger.CreatedAt)
		if err != nil {
			return observedHostedCheck{}
		}
		for _, publication := range publications {
			if publication.HeadSHA == attempt.Anchor.CandidateSHA && !publication.RequestedAt.IsZero() &&
				(startedBefore.IsZero() || publication.RequestedAt.Before(startedBefore)) {
				startedBefore = publication.RequestedAt
			}
		}
	}
	activity, err := checks.ObserveHostedCheck(ctx, repository, attempt.Anchor.CandidateSHA, trigger.CreatedAt, startedBefore, checkID)
	if err != nil || activity.SourceID <= 0 || checkID != 0 && activity.SourceID != checkID {
		return observedHostedCheck{}
	}
	started := activity.StartedAt
	if started.IsZero() {
		started = activity.CreatedAt
	}
	if started.IsZero() && checkID != 0 {
		started, _ = time.Parse(time.RFC3339Nano, prior.CheckStartedAt)
	}
	if started.IsZero() || started.Before(trigger.CreatedAt) || started.After(activity.ObservedAt) ||
		checkID != 0 && prior.CheckStartedAt != started.UTC().Format(time.RFC3339Nano) {
		return observedHostedCheck{}
	}
	v := reviewexec.ActivityEvidence{
		AttemptID: attempt.ID, HeadSHA: attempt.Anchor.CandidateSHA, Kind: "hosted_check_observed",
		ObservedAt: activity.ObservedAt.Format(time.RFC3339Nano), TriggerID: strconv.FormatInt(trigger.CommentID, 10),
		CheckRunID: activity.SourceID, CheckStartedAt: started.UTC().Format(time.RFC3339Nano),
	}
	// A commit status can prove progress, but it has no exact terminal check
	// identity. A successful check may still publish a result after it ends.
	if activity.State != "active" {
		if activity.State != "idle" || activity.CompletedAt.IsZero() || activity.CompletedAt.Before(started) || activity.CompletedAt.After(activity.ObservedAt) {
			return observedHostedCheck{}
		}
		v.CheckFinishedAt = activity.CompletedAt.UTC().Format(time.RFC3339Nano)
		switch activity.Conclusion {
		case "cancelled", "failure", "timed_out", "stale", "action_required":
			v.CheckStopped = true
		}
	}
	if err := engine.RecordActivityEvidence(ctx, project, attempt.ID, v); err != nil {
		return observedHostedCheck{}
	}
	seen.running = v.CheckFinishedAt == ""
	if prior != nil && prior.CheckFinishedAt != "" {
		seen.stopped = prior.CheckStopped && v.CheckStopped
		if !seen.running {
			seen.finishedAt, _ = time.Parse(time.RFC3339Nano, prior.CheckFinishedAt)
		}
		return seen
	}
	if settle && activity.CheckStatus == "in_progress" {
		seen.ended = settleFromNewerHostedReview(ctx, checks, engine, attempt, repository, v, started)
		return seen
	}
	seen.stopped = v.CheckStopped
	return seen
}

func settleFromNewerHostedReview(ctx context.Context, checks hostedCheckReader, engine *reviewexec.Engine, attempt reviewexec.Attempt, repository string, original reviewexec.ActivityEvidence, started time.Time) bool {
	publications, err := engine.NewerHostedPublications(ctx, attempt, started)
	if err != nil {
		return false
	}
	for _, publication := range publications {
		earliest := publication.RequestedAt
		if earliest.IsZero() {
			earliest = started.Add(time.Nanosecond)
		}
		check, err := checks.ObserveHostedCheck(ctx, repository, publication.HeadSHA, earliest, publication.PublishedAt.Add(time.Nanosecond), 0)
		if err == nil && reviewexec.HostedNewerCheckMatches(original.CheckRunID, started, publication, check) &&
			engine.SettleHostedAfterNewerReview(ctx, attempt, original, publication, check) == nil {
			return true
		}
	}
	return false
}

func (d *HostedDriver) observeAbandonedHostedCheck(ctx context.Context, candidate reviewexec.HostedRecoveryCandidate) {
	ctx, cancel := context.WithTimeout(reviewprovider.WithGitHubCaller(ctx, "hosted_recovery"), hostedRecoveryInterval)
	defer cancel()
	a, prior, submitted, err := d.engine.AbandonedHostedCheck(ctx, candidate, d.capability.ID)
	if err != nil || a.Anchor == nil {
		return
	}
	triggerID, err := strconv.ParseInt(a.ExternalID, 10, 64)
	if err != nil {
		return
	}
	if submitted == "" && prior.CheckRunID != 0 {
		submitted = prior.CheckStartedAt
	}
	triggerAt, err := time.Parse(time.RFC3339Nano, submitted)
	if err != nil {
		return
	}
	observeHostedCheck(ctx, d.abandonedCheckReader(), d.engine, candidate.ProjectID, a, a.Anchor.Repository,
		reviewprovider.HostedTriggerRecovery{CommentID: triggerID, CreatedAt: triggerAt}, true)
}

// hostedStopConfirmation is how long after its check ended a review whose
// PR moved is read once more before it is settled. A result published
// around the end is found by that read.
const hostedStopConfirmation = 3 * time.Minute

// hostedSupersededGrace is the trigger age after which a review whose PR
// moved or closed is settled without waiting for that second read.
var hostedSupersededGrace = 40 * time.Minute

type hostedPullReader interface {
	Pull(context.Context, string, int64) (reviewprovider.Pull, error)
}

// hostedMovedSettlement names the reason that ends a review with no usable
// result once its check is over, or "" to keep waiting. The caller passes
// this pass's fresh read time: a reused unchanged capture keeps its first
// observation time, which never ages past the grace (FireController #203).
// Only a PR that really moved is settled (hostedMove).
func hostedMovedSettlement(reason string, check observedHostedCheck, triggered, observedAt time.Time) string {
	confirmed := !check.finishedAt.IsZero() && observedAt.Sub(check.finishedAt) >= hostedStopConfirmation
	aged := !triggered.IsZero() && observedAt.Sub(triggered) >= hostedSupersededGrace
	switch {
	case !confirmed && !aged || check.running:
		return ""
	case reason == "publication_not_proven" && check.stopped:
		return reviewexec.HostedSupersededReason
	case reason == "comparison_unproven":
		// CodeRabbit finished, but its range is not the one asked for.
		return reviewexec.HostedComparisonChangedReason
	}
	return ""
}

// hostedMove reads the PR afresh and reports whether it moved away from the
// posted comparison: a new head, another base branch, or no longer open.
// The base branch's own new commits don't count; a review survives those.
func hostedMove(ctx context.Context, reader HostedRecoveryReader, repository string, anchor reviewexec.Anchor) (reviewexec.HostedMove, bool) {
	pulls, ok := reader.(hostedPullReader)
	if !ok {
		return reviewexec.HostedMove{}, false
	}
	pull, err := pulls.Pull(ctx, repository, anchor.PullNumber)
	if err != nil || pull.Number != anchor.PullNumber || pull.HeadSHA == "" {
		return reviewexec.HostedMove{}, false
	}
	return reviewexec.HostedMove{HeadSHA: pull.HeadSHA, BaseRef: pull.BaseRef, State: pull.State},
		pull.HeadSHA != anchor.CandidateSHA || pull.State != "open" || pull.BaseRef != "" && pull.BaseRef != anchor.BaseRef
}

// RecoveredHosted reports one bounded recovery pass, not policy sufficiency or
// finalization. Pending findings remain pending after execution completes.
type RecoveredHosted struct {
	State            string `json:"state"`
	Reason           string `json:"reason"`
	EvidenceID       string `json:"evidence_id,omitempty"`
	TriggerCommentID int64  `json:"trigger_comment_id,omitempty"`
}

// RecoverHosted observes exactly one retained attempt through its original
// operator capability. It journals source before adoption, publishes complete
// evidence before settlement, and can resume those local steps after failure.
// The caller owns scheduling; this function does not poll, repost or spend.
func RecoverHosted(ctx context.Context, reader HostedRecoveryReader, captures *HostedCaptureStore, engine *reviewexec.Engine, project, attemptID, capabilityID string, postingActor, providerActor reviewprovider.Author) (RecoveredHosted, error) {
	return observeHostedAttempt(ctx, reader, captures, engine, project, attemptID, capabilityID, postingActor, providerActor, true)
}

// A live driver leaves terminal settlement to its supervising journal owner.
// Restart recovery uses the identical observation and publication path, then
// settles itself because no live supervisor owns that interrupted dispatch.
func observeHostedAttempt(ctx context.Context, reader HostedRecoveryReader, captures *HostedCaptureStore, engine *reviewexec.Engine, project, attemptID, capabilityID string, postingActor, providerActor reviewprovider.Author, settle bool) (result RecoveredHosted, failure error) {
	if ctx == nil || reader == nil || captures == nil || engine == nil {
		return RecoveredHosted{}, core.Fail("validation_failed", "Use the configured hosted recovery capability.", 400)
	}
	ctx, cancel := context.WithTimeout(reviewprovider.WithGitHubCaller(ctx, "hosted_recovery"), 20*time.Second)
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
	if attempt.State == "rate_limited" || attempt.State == "failed" && (bound.Operation.Reason == "hosted_review_skipped" || bound.Operation.Reason == reviewexec.HostedSupersededReason || bound.Operation.Reason == reviewexec.HostedComparisonChangedReason || bound.Operation.Reason == reviewexec.HostedFinishedIncompleteReason) {
		result.Reason = bound.Operation.Reason
		return result, nil
	}
	check := engine.BeginHostedObserver(capabilityID, project, attempt.OperationID, attempt.ID)
	var sourceAt time.Time
	defer func() {
		reason := hostedRecoveryObserverReason(result.Reason, failure)
		engine.FinishHostedObserver(check, time.Now().UTC(), sourceAt, reason, hostedObserverFailure(reason, failure))
		if failure == nil && (result.State == "cancelled" || result.State == "completed" || result.State == "rate_limited" || result.State == "failed") {
			engine.ForgetHostedObserver(check)
		}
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
				result.TriggerCommentID, sourceAt = trigger.CommentID, record.Snapshot.ObservedAt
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
	saved, retained, err := retainHostedObservation(ctx, captures, engine, attempt, record)
	if err != nil {
		result.Reason = "observation_unavailable"
		return result, err
	}
	if saved.Reason != "capture_retained" {
		result.Reason = saved.Reason
		return result, nil
	}
	// Claim fresh source only after its capture and journal references validate.
	// Reused immutable source still proves a fresh check, not provider activity.
	sourceAt = snapshot.ObservedAt
	trigger, err := reviewprovider.RecoverHostedTrigger(retained.Snapshot.IssueComments, true, intent, retained.PostingActor, retained.EarliestPosting, retained.Snapshot.ObservedAt)
	if err != nil || trigger.State != "adopted" {
		result.Reason = trigger.Reason
		if err == nil && settle && attempt.State == "uncertain" && attempt.ExternalID == "" && trigger.Reason == "trigger_not_proven" {
			// The PR was read in full and our comment is not there.
			lost, err := engine.ReleaseLostHosted(ctx, project, attempt.ID, attempt.Revision, snapshot.ObservedAt)
			if lost {
				result.State, result.Reason = "failed", reviewexec.HostedRequestLostReason
			}
			return result, err
		}
		return result, err
	}
	engine.ForgetLostHosted(attempt.ID)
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
	captured, err := publishHostedEvidence(ctx, captures, engine, attempt, retained, saved)
	if err != nil || !captured.Complete {
		if err == nil && captured.rejectionState == "" && !captured.commandFinished && !captured.publicationFinished {
			check := observeHostedCheck(ctx, reader, engine, project, attempt, repository.FullName, trigger, settle)
			if check.ended {
				result.State, result.Reason = "cancelled", reviewexec.HostedEndedWithoutResultReason
				return result, nil
			}
			if settle && attempt.State == "active" {
				if reason := hostedMovedSettlement(captured.Reason, check, trigger.CreatedAt, snapshot.ObservedAt); reason != "" {
					if move, moved := hostedMove(ctx, reader, repository.FullName, anchor); moved {
						// Pushes still arriving would stop the replacement too.
						if reason == reviewexec.HostedSupersededReason && move.State == "open" && move.HeadSHA != anchor.CandidateSHA && snapshot.ObservedAt.Sub(trigger.CreatedAt) < hostedSupersededGrace {
							if quiet, err := engine.HostedHeadQuiet(ctx, project, anchor.PullNumber, move.HeadSHA, snapshot.ObservedAt); err != nil || !quiet {
								result.State, result.Reason = attempt.State, captured.Reason
								return result, err
							}
						}
						result.State, result.Reason = "failed", reason
						_, err = engine.SettleHostedMoved(ctx, attempt, reason, externalID, move)
						return result, err
					}
				}
			}
		}
		// On a pending result, backfill even when this pass reused identical
		// source. Successful repeats need no diagnostic write transaction.
		if bound.SubmissionAt != trigger.CreatedAt.Format(time.RFC3339Nano) {
			defer func() {
				if result.State == "active" || result.State == "uncertain" {
					_ = engine.RecordHostedSubmissionEvidence(ctx, project, attempt.ID, anchor, trigger, retained.Snapshot.ObservedAt)
				}
			}()
		}
		result.Reason = captured.Reason
		if err == nil && captured.rejectionState != "" {
			result.State = captured.rejectionState
			if settle {
				_, err = engine.Advance(ctx, project, attempt.ID, attempt.Revision, result.State, result.Reason, externalID)
			}
			return result, err
		}
		if err == nil && (captured.commandFinished || captured.publicationFinished) {
			result.State, result.Reason = "uncertain", "hosted_finished_inventory_unproven"
			if settle && !finishedUnproven {
				_, err = engine.Advance(ctx, project, attempt.ID, attempt.Revision, "uncertain", result.Reason, externalID)
			} else if settle && finishedUnproven && captured.commandFinished {
				// A fresh, complete collection has again proved the original
				// provider command finished. Missing inventory remains incomplete,
				// but cannot occupy the repository lane indefinitely.
				_, err = engine.ReleaseFinishedHosted(ctx, project, attempt.ID, attempt.Revision, reviewexec.HostedIncompleteCapture{
					CaptureID: captured.Capture.ID, SHA256: captured.Capture.SHA256, Bytes: captured.Capture.Bytes,
				})
				var refusal *core.Error
				if errors.As(err, &refusal) && refusal.Code == "hosted_incomplete_grace" {
					err = nil
				} else if err == nil {
					result.State, result.Reason = "failed", reviewexec.HostedFinishedIncompleteReason
				}
			}
		}
		return result, err
	}
	return finish(captured.Receipt.ID)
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
