package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

const (
	// HostedSupersededReason settles a posted Hosted review that CodeRabbit
	// stopped without a result after its PR moved or closed.
	HostedSupersededReason = "target_superseded"
	// HostedComparisonChangedReason settles a posted Hosted review whose
	// result covers another comparison because its PR moved. The ordinary
	// external import keeps its findings; it never earns the original round.
	HostedComparisonChangedReason = "hosted_comparison_changed"
)

// HostedMove is a fresh read of a PR that no longer matches a posted review.
type HostedMove struct{ HeadSHA, BaseRef, State string }

// lateHostedResultSQL matches settled Hosted requests, aliased o, whose own
// result can still arrive and earn the original round (hostedLateResultEligible).
func lateHostedResultSQL(o string) string {
	return `(` + o + `.state='cancelled' AND ` + o + `.reason IN ('operator_abandoned_pending','` + HostedEndedWithoutResultReason + `') OR ` +
		o + `.state='failed' AND ` + o + `.reason='` + HostedSupersededReason + `')`
}

// SettleHostedMoved ends a posted review its PR moved away from. In the same
// transaction it asks again within the ordinary limits and tells the PR's
// agent once. The lost review uses no round.
func (e *Engine) SettleHostedMoved(ctx context.Context, a Attempt, reason, externalID string, move HostedMove) (Attempt, error) {
	if a.Anchor == nil || reason != HostedSupersededReason && reason != HostedComparisonChangedReason || !sha.MatchString(move.HeadSHA) ||
		move.State == "open" && move.HeadSHA == a.Anchor.CandidateSHA && (move.BaseRef == "" || move.BaseRef == a.Anchor.BaseRef) {
		return Attempt{}, invalid()
	}
	guard := func(_ context.Context, _ *sql.Tx, current Attempt, o Operation) error {
		if current.Anchor == nil || *current.Anchor != *a.Anchor || o.Channel != "hosted" || o.AttemptID != current.ID {
			return conflict()
		}
		return nil
	}
	refiled := false
	next, err := e.advanceThen(ctx, a.ProjectID, a.ID, a.Revision, "failed", reason, externalID, nil, guard, func(ctx context.Context, tx *sql.Tx, _ Attempt, o Operation) error {
		var err error
		refiled, err = e.followHostedMove(ctx, tx, o, *a.Anchor, reason, move)
		return err
	})
	if err == nil && refiled {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
	return next, err
}

func (e *Engine) followHostedMove(ctx context.Context, tx *sql.Tx, o Operation, anchor Anchor, reason string, move HostedMove) (bool, error) {
	if move.State != "open" {
		return false, nil // A closed PR needs no further review.
	}
	selection, err := automaticOperationSelection(ctx, tx, o)
	if err != nil {
		return false, err
	}
	// Automatic scheduling asks for the new comparison itself once this
	// request is settled. An explicit request is filed again here, unless its
	// mismatched result is about to arrive and needs handling first.
	var held string
	switch {
	case selection != "":
		held, err = automaticHostedHold(ctx, tx, o.ProjectID, o.PullNumber)
	case reason == HostedSupersededReason:
		held, err = e.refileMovedHosted(ctx, tx, o, move.HeadSHA)
	default:
		held = "result_unhandled"
	}
	if err != nil {
		return false, err
	}
	refiled := selection == "" && held == ""
	if e.publishQueue == nil {
		return refiled, nil
	}
	return refiled, publishMovedReviewNotice(ctx, tx, o, anchor, reason, move, selection != "", held)
}

// automaticHostedHold names a standing hold that keeps automatic scheduling
// from asking again, or "" when it will when the PR's turn comes.
func automaticHostedHold(ctx context.Context, tx *sql.Tx, project string, pull int64) (string, error) {
	s, err := readScheduling(ctx, tx, project)
	if err != nil {
		return "", err
	}
	if !automaticChannelEnabled(s, "hosted") {
		return "automatic_reviews_off", nil
	}
	c, _, err := readConfiguration(ctx, tx, project)
	if err != nil {
		return "", err
	}
	if !slices.Contains(c.Queue, pull) || !slices.Contains(c.Channels, "hosted") {
		return "review_not_configured", nil
	}
	rounds, err := readRoundRecord(ctx, tx, project, pull, "hosted")
	if err != nil {
		return "", err
	}
	if err = checkRoundOpen(rounds.RoundControl); err != nil {
		return refusalCode(err), nil
	}
	if c.Paused {
		return "reviews_paused", nil
	}
	if err = requirePullScheduling(ctx, tx, project, pull); err != nil {
		var refusal *core.Error
		if errors.As(err, &refusal) && refusal.Code == "pull_scheduling_paused" {
			return refusal.Code, nil
		}
		return "", err
	}
	return "", nil
}

func refusalCode(err error) string {
	var refusal *core.Error
	if !errors.As(err, &refusal) {
		return "review_held"
	}
	if details, ok := refusal.Details.(map[string]string); ok && details["reason"] != "" {
		return details["reason"]
	}
	return refusal.Code
}

// refileMovedHosted files one ordinary request for the new head under the
// original requester's still-current authority. The request's own overrides
// were for the old comparison, so they are not carried over.
func (e *Engine) refileMovedHosted(ctx context.Context, tx *sql.Tx, o Operation, head string) (string, error) {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT hosted_moved_request`); err != nil {
		return "", err
	}
	err := func() error {
		scope, err := e.hostedReplyScope(ctx, tx, o)
		if err != nil {
			return err
		}
		_, revision, err := readConfiguration(ctx, tx, o.ProjectID)
		if err != nil {
			return err
		}
		_, err = e.enqueueRequestTx(ctx, tx, scope, Request{ExpectedConfigurationRevision: revision, PullNumber: o.PullNumber, Channel: "hosted", HeadSHA: head}, "")
		return err
	}()
	held := ""
	if err != nil {
		var refusal *core.Error
		if !errors.As(err, &refusal) || (refusal.Status < 400 || refusal.Status >= 500) && refusal.Message != reviewRequestCapacityMessage {
			return "", err
		}
		held = refusalCode(err)
		if _, err := tx.ExecContext(ctx, `ROLLBACK TO hosted_moved_request`); err != nil {
			return "", err
		}
	}
	_, err = tx.ExecContext(ctx, `RELEASE hosted_moved_request`)
	return held, err
}

func publishMovedReviewNotice(ctx context.Context, tx *sql.Tx, o Operation, anchor Anchor, reason string, move HostedMove, automatic bool, held string) error {
	change := "its commit changed"
	if move.BaseRef != "" && move.BaseRef != anchor.BaseRef {
		if move.HeadSHA == anchor.CandidateSHA {
			change = "its base branch changed"
		} else {
			change = "its commit and base branch changed"
		}
	}
	lost := "CodeRabbit stopped without a result after " + change + " during the review. That wasted a CodeRabbit review."
	if reason == HostedComparisonChangedReason {
		lost = "CodeRabbit's result doesn't match this request because " + change + " during the review. Its findings are kept as a separate result."
	}
	next := "FireController has asked for the review again, so you don't need to. Hold pushes and base changes while it runs, unless they can't wait."
	if automatic {
		next = "FireController will ask for the review again when the PR's turn comes, so you don't need to. Hold pushes and base changes while it runs, unless they can't wait."
	}
	if automatic && reason == HostedComparisonChangedReason {
		next = "Handle those findings first. FireController will then ask for the review again when the PR's turn comes."
	}
	switch held {
	case "":
	case "result_unhandled":
		next = "Handle those findings first, then request another review if you still need it."
	case "review_round_complete", "review_round_capacity":
		next = "It was not asked for again: this PR has no Hosted rounds left."
	case "review_round_closed":
		next = "It was not asked for again: Hosted reviews are closed for this PR."
	case "automatic_reviews_off":
		next = "It was not asked for again: automatic Hosted reviews are off. Request one if you still need it."
	case "reviews_paused", "pull_scheduling_paused":
		next = "It was not asked for again because reviews are paused. Request one once they resume."
		if automatic {
			next = "Reviews are paused, so FireController will ask for it again once they resume."
		}
	default:
		next = fmt.Sprintf("It was not asked for again (%s). Request one once that is cleared.", held)
	}
	body := fmt.Sprintf("Hosted review lost for PR #%d.\n%s It used no round.\n%s\nOperation: %s", o.PullNumber, lost, next, o.ID)
	scope := core.Scope{ProjectID: o.ProjectID, PrincipalID: o.ActorID, WorkerID: o.WorkerID}
	key := "review-moved:" + o.ID
	attention := inbox.Attention{PullNumber: o.PullNumber, Lane: "hosted", Kind: inbox.AttentionStop, OperationID: o.ID}
	if automatic || o.WorkerID == "" {
		return reviews.PublishFollowerNotice(ctx, tx, scope, o.PullNumber, key, body, attention)
	}
	preference, err := reviews.ReadFollowing(ctx, tx, o.ProjectID, o.WorkerID, o.PullNumber)
	if err != nil || preference.Mode != "auto" && preference.Mode != "follow" {
		return err
	}
	_, err = inbox.PublishControllerAttention(ctx, tx, scope, key, o.WorkerID, body, attention)
	return err
}
