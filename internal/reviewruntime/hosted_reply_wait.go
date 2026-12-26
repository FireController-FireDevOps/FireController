package reviewruntime

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const hostedReplyWaitInterval = time.Minute

// replyWaitLoop rechecks allowance queries that got no reply during
// preparation. It only reads GitHub; any review starts through a fresh request
// with its own allowance query and the normal admission checks.
func (d *HostedDriver) replyWaitLoop(ctx context.Context) {
	// A real timer, not the test wait seam, so a fast fake wait cannot spin this loop.
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		d.checkReplyWaits(ctx)
		timer.Reset(hostedReplyWaitInterval)
	}
}

func (d *HostedDriver) checkReplyWaits(ctx context.Context) {
	checks, err := d.engine.DueHostedReplyChecks(ctx, d.capability.ID)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("hosted reply wait selection failed", "error", err)
		}
		return
	}
	for _, check := range checks {
		if ctx.Err() != nil {
			return
		}
		seen, err := d.observeReply(ctx, check)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			seen = hostedReplyReadFailure(err)
		}
		if _, err := d.engine.RecordHostedReplyCheck(ctx, check, seen); err != nil && ctx.Err() == nil {
			slog.Warn("hosted reply wait update failed", "operation_id", check.OperationID, "error", err)
		}
	}
}

// observeReply reads the pull request and its comments and attributes a reply
// to the waiting query with the same rule preparation uses: the first
// CodeRabbit reply after this query and before any newer command on the pull
// request (reviewprovider.ResolveHostedAllowance). A reply that cannot be
// attributed to this query is ignored, so a late answer to another query never
// drives this wait.
func (d *HostedDriver) observeReply(ctx context.Context, check reviewexec.HostedReplyCheck) (reviewexec.HostedReplyObservation, error) {
	ctx, cancel := context.WithTimeout(reviewprovider.WithGitHubCaller(ctx, "hosted_recovery"), reviewexec.HostedReplyCallTimeout)
	defer cancel()
	query := check.Query
	repository := check.Repository
	if repository == "" {
		return reviewexec.HostedReplyObservation{}, errors.New("current hosted reply repository binding unavailable")
	}
	pull, err := d.provider.Pull(ctx, repository, check.PullNumber)
	if err != nil {
		return reviewexec.HostedReplyObservation{}, err
	}
	seen := reviewexec.HostedReplyObservation{CurrentHeadSHA: pull.HeadSHA, Open: pull.RepositoryID == query.Anchor.RepositoryID && pull.Number == check.PullNumber && pull.State == "open" && !pull.Merged}
	if !seen.Open || seen.CurrentHeadSHA != check.HeadSHA {
		return seen, nil
	}
	comments, err := d.provider.IssueComments(ctx, repository, check.PullNumber)
	if err != nil {
		return reviewexec.HostedReplyObservation{}, err
	}
	return attributeHostedReply(seen, query, comments, time.Now().UTC())
}

// An unavailable GitHub read is neither observed silence nor proof that the
// target moved. Apply only the existing typed, proven rate-limit floor.
func hostedReplyReadFailure(err error) reviewexec.HostedReplyObservation {
	seen := reviewexec.HostedReplyObservation{SourceReadFailed: true}
	var failure *reviewprovider.Error
	if errors.As(err, &failure) && failure.Code == "provider_rate_limited" &&
		(failure.Status == http.StatusTooManyRequests || failure.Status == http.StatusForbidden) &&
		!failure.OutcomeUnknown && failure.RetryTiming.State == "proven" &&
		!failure.RetryTiming.ObservedAt.IsZero() &&
		failure.RetryTiming.NotBefore.After(failure.RetryTiming.ObservedAt) &&
		failure.RetryTiming.NotBefore.Sub(failure.RetryTiming.ObservedAt) <= 24*time.Hour {
		seen.SourceRetryNotBefore = failure.RetryTiming.NotBefore
	}
	return seen
}

func attributeHostedReply(seen reviewexec.HostedReplyObservation, query reviewexec.HostedAllowanceQuery, comments []reviewprovider.IssueComment, observedAt time.Time) (reviewexec.HostedReplyObservation, error) {
	earliest, err := time.Parse(time.RFC3339Nano, query.EarliestPosting)
	if err != nil {
		return reviewexec.HostedReplyObservation{}, err
	}
	intent := reviewprovider.HostedTriggerIntent{OperationID: query.OperationID, AttemptID: query.AttemptID, HeadSHA: query.Anchor.CandidateSHA}
	observation, err := reviewprovider.ResolveHostedAllowance(reviewprovider.HostedAllowanceSnapshot{IssueComments: comments, Complete: true, ObservedAt: observedAt},
		intent, query.PostingActor, query.ProviderActor, earliest.Truncate(time.Second))
	if err != nil {
		return reviewexec.HostedReplyObservation{}, err
	}
	if query.Comment != nil && observation.QueryCommentID != 0 && observation.QueryCommentID != query.Comment.ID {
		return seen, nil // not the retained query: attribute nothing
	}
	switch observation.State {
	case "available_observed":
		seen.Replied = true
	case "cooldown_observed":
		seen.Replied, seen.RetryNotBefore = true, observation.RetryNotBefore
	}
	return seen, nil
}
