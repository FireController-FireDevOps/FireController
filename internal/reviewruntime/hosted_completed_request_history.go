package reviewruntime

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// readCompletedHostedRequestHistory retrieves one native historical request
// whose exact attempt and comment IDs are already known. It does not classify
// a current provider response or modify current attribution.
func readCompletedHostedRequestHistory(ctx context.Context, engine *reviewexec.Engine, captures *HostedCaptureStore, project, capabilityID, priorAttemptID string, priorCommentID int64, current HostedCaptureRecord) (reviewexec.RetainedCompletedHostedRequest, bool, error) {
	var empty reviewexec.RetainedCompletedHostedRequest
	if engine == nil || captures == nil || !validHostedCapture(current.Intent.AttemptID, current) {
		return empty, false, captureError("validation_failed")
	}
	link, found, err := engine.ReadCompletedHostedRequestLink(ctx, project, capabilityID, priorAttemptID, current.RepositoryID, current.PullNumber, priorCommentID)
	if err != nil || !found {
		return empty, false, err
	}
	prior, err := captures.Read(ctx, priorAttemptID, CaptureReference{ID: link.CaptureID, SHA256: link.CaptureSHA256, Bytes: link.CaptureBytes})
	if err != nil {
		return empty, false, err
	}
	if !completedHostedSourceMatches(link, prior, current) {
		return empty, false, nil
	}
	return link, true, nil
}

// completedHostedSourceMatches compares retained immutable source with the
// same exact current comment. Time only bounds a positively identified
// historical record; it does not assign replies to requests.
func completedHostedSourceMatches(link reviewexec.RetainedCompletedHostedRequest, prior, current HostedCaptureRecord) bool {
	sameActor := func(a, b reviewprovider.Author) bool {
		return a.ID > 0 && a.Kind != "" && a.ID == b.ID && a.Kind == b.Kind
	}
	if link.AttemptID == current.Intent.AttemptID ||
		prior.Intent.AttemptID != link.AttemptID || prior.Intent.OperationID != link.OperationID || prior.Intent.HeadSHA != link.Anchor.CandidateSHA ||
		prior.RepositoryID != link.Anchor.RepositoryID || prior.RepositoryID != current.RepositoryID ||
		prior.PullNumber != link.Anchor.PullNumber || prior.PullNumber != current.PullNumber ||
		prior.Repository != link.Anchor.Repository || prior.Repository != current.Repository ||
		!sameActor(prior.PostingActor, current.PostingActor) || !sameActor(prior.ProviderActor, current.ProviderActor) ||
		!prior.Snapshot.Complete || !current.Snapshot.Complete {
		return false
	}
	previous, err := reviewprovider.RecoverHostedTrigger(prior.Snapshot.IssueComments, prior.Snapshot.Complete, prior.Intent, prior.PostingActor, prior.EarliestPosting, prior.Snapshot.ObservedAt)
	if err != nil || previous.State != "adopted" || previous.CommentID != link.TriggerCommentID {
		return false
	}
	now, err := reviewprovider.RecoverHostedTrigger(current.Snapshot.IssueComments, current.Snapshot.Complete, current.Intent, current.PostingActor, current.EarliestPosting, current.Snapshot.ObservedAt)
	if err != nil || now.State != "adopted" || now.CommentID == previous.CommentID ||
		link.FinishedAt.IsZero() || link.FinishedAt.Before(previous.CreatedAt) ||
		!prior.Snapshot.ObservedAt.Before(now.CreatedAt) || link.FinishedAt.After(prior.Snapshot.ObservedAt) {
		return false
	}
	var priorComment, currentComment reviewprovider.IssueComment
	priorCount, currentCount := 0, 0
	for _, c := range prior.Snapshot.IssueComments {
		if c.ID == previous.CommentID {
			priorCount++
			priorComment = c
		}
	}
	for _, c := range current.Snapshot.IssueComments {
		if c.ID == previous.CommentID {
			currentCount++
			currentComment = c
		}
	}
	if priorCount != 1 || currentCount != 1 {
		return false
	}
	body, err := reviewprovider.HostedTriggerBody(prior.Intent)
	return err == nil && priorComment.Body == body && currentComment.Body == body &&
		sameActor(priorComment.Author, prior.PostingActor) && sameActor(currentComment.Author, current.PostingActor) &&
		priorComment.CreatedAt.Equal(previous.CreatedAt) && currentComment.CreatedAt.Equal(previous.CreatedAt) &&
		priorComment.UpdatedAt.Equal(previous.CreatedAt) && currentComment.UpdatedAt.Equal(previous.CreatedAt)
}

// retainedHostedChatRefusal only supplies exact historical native references
// to the refusal-only parser. Unknown or unreadable history stays outstanding.
func retainedHostedChatRefusal(ctx context.Context, engine *reviewexec.Engine, captures *HostedCaptureStore, project, capabilityID string, current HostedCaptureRecord) bool {
	candidates := reviewprovider.PriorHostedRequestsForRefusal(current.Snapshot, current.Intent, current.PostingActor, current.ProviderActor, current.EarliestPosting)
	var completed []reviewprovider.PriorHostedRequest
	for _, candidate := range candidates {
		link, found, err := readCompletedHostedRequestHistory(ctx, engine, captures, project, capabilityID, candidate.Intent.AttemptID, candidate.CommentID, current)
		if ctx.Err() != nil {
			return false
		}
		if err == nil && found && link.OperationID == candidate.Intent.OperationID &&
			link.AttemptID == candidate.Intent.AttemptID && link.Anchor.CandidateSHA == candidate.Intent.HeadSHA &&
			link.TriggerCommentID == candidate.CommentID {
			completed = append(completed, candidate)
		}
	}
	return reviewprovider.HostedChatRefusalWithCompletedHistory(current.Snapshot, current.Intent, current.PostingActor, current.ProviderActor, current.EarliestPosting, completed)
}
