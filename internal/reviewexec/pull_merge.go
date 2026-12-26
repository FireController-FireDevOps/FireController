package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

type pullMergeProvider interface {
	ReadPullMergeTarget(context.Context, string, int64, int64) (reviewprovider.PullMergeTarget, error)
	ChangePullMerge(context.Context, reviewprovider.PullMergeTarget, string, string) (reviewprovider.Pull, error)
	RequiredCheckAuthority(ctx context.Context, repository, branch string) (reviewprovider.RequiredCheckAuthority, error)
}

// SetPullMergeProvider binds the same credential used by the native source and
// GitHub write adapters. It is configured before the HTTP service starts.
func (e *Engine) SetPullMergeProvider(capability string, provider pullMergeProvider) {
	if e.pullMergeProviders == nil {
		e.pullMergeProviders = make(map[string]pullMergeProvider)
	}
	e.pullMergeProviders[capability] = provider
}

type pullMergeRequest struct {
	Action  string `json:"action"`
	HeadSHA string `json:"head_sha"`
	BaseRef string `json:"base_ref"`
}

type pullMergeReceipt struct {
	Number int64  `json:"pull_number"`
	State  string `json:"state"`
}

type pullMergeBinding struct {
	repositoryID int64
	repository   string
	capability   string
	channels     []string
	pins         map[int64]reviews.SourceMetadataPin
}

func (e *Engine) pullMergeHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	number, err := strconv.ParseInt(r.PathValue("pull_number"), 10, 32)
	if err != nil || number < 1 {
		core.WriteError(w, invalid())
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var input pullMergeRequest
	if err := core.ReadJSON(w, r, &input); err != nil {
		core.WriteError(w, err)
		return
	}
	if !sha.MatchString(input.HeadSHA) || input.BaseRef == "" || len(input.BaseRef) > 256 ||
		!slices.Contains([]string{"enable", "disable", "merge", "cancel"}, input.Action) {
		core.WriteError(w, invalid())
		return
	}
	key, err := core.IdempotencyKey(r, "idempotency_key_required")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var state string
	if input.Action == "cancel" {
		state, err = e.cancelMerge(ctx, scope, number, input, key)
	} else {
		state, err = e.changePullMerge(ctx, scope, number, input, key)
	}
	if err != nil {
		code := ""
		if failure, ok := errors.AsType[*core.Error](err); ok {
			code = failure.Code
		}
		slog.WarnContext(ctx, "merge action refused", "project_id", scope.ProjectID, "pull", number, "action", input.Action, "head", input.HeadSHA, "code", code, "reason", err.Error())
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, pullMergeReceipt{Number: number, State: state})
}

func (e *Engine) readPullMergeBinding(ctx context.Context, scope core.Scope, number int64) (pullMergeBinding, error) {
	var b pullMergeBinding
	err := e.store.ReadForWrite(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metadata
			WHERE (key='restore:provider_state' AND value='held') OR (key='restore:state' AND value='inactive'))`).Scan(&held); err != nil {
			return err
		}
		if held {
			return core.Fail("github_merge_held", "GitHub actions are held until provider access is restored.", http.StatusConflict)
		}
		c, _, err := readConfiguration(ctx, tx, scope.ProjectID)
		if err != nil {
			return err
		}
		if !slices.Contains(c.Queue, number) {
			return core.Fail("github_merge_unenrolled", "This PR is no longer in the execution queue.", http.StatusConflict)
		}
		b.capability, b.channels = c.CapabilityID, c.Channels
		if err := tx.QueryRowContext(ctx, `SELECT github_repository_id,repository FROM projects WHERE id=?`, scope.ProjectID).Scan(&b.repositoryID, &b.repository); err != nil {
			return err
		}
		b.pins, err = reviews.PinSourceMetadata(ctx, tx, scope.ProjectID, []int64{number})
		if err == nil && len(b.pins) == 0 {
			return core.Fail("github_merge_changed", "FireController has no current GitHub details for this PR yet. Try again shortly.", http.StatusConflict)
		}
		return err
	})
	return b, err
}

func (e *Engine) requirePullMergeClosure(ctx context.Context, scope core.Scope, number int64, channels []string) error {
	progress, err := e.readRoundProgress(ctx, scope, []int64{number}, roundProgressView{stages: true, fixes: true, incomingRoutes: true})
	if err != nil {
		return err
	}
	// An unreadable count is not zero: don't merge over findings nobody can see.
	if len(progress.Items) == 1 && progress.Items[0].IncomingRoutesPending == nil {
		return core.Fail("github_merge_reviews_open", "FireController can’t read this PR’s incoming findings right now. Try again shortly.", http.StatusConflict)
	}
	if len(progress.Items) != 1 || !pullMergeReviewClosed(progress.Items[0], channels) {
		return errPullMergeReviewsOpen
	}
	return nil
}

var errPullMergeReviewsOpen = core.Fail("github_merge_reviews_open", "Close reviews and settle pending review work before using this control.", http.StatusConflict)

// requirePullMergeEnable allows auto-merge once reviews close, or earlier while
// the merge gate's own review records hold this PR. The caller must also know
// that GitHub requires the gate on the base branch.
func (e *Engine) requirePullMergeEnable(ctx context.Context, scope core.Scope, number int64, head string, channels []string) (early bool, err error) {
	err = e.requirePullMergeClosure(ctx, scope, number, channels)
	if !errors.Is(err, errPullMergeReviewsOpen) {
		return false, err
	}
	held := false
	if err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		current, policy, err := readMergeGateProject(ctx, tx, scope.ProjectID)
		if err != nil {
			return err
		}
		reasons, err := e.mergeGateReasons(ctx, tx, current, policy, number, head)
		// The commit check clears by itself, so it doesn't wait for reviews.
		held = slices.ContainsFunc(reasons, func(reason string) bool { return reason != "author_commits_unchecked" })
		return err
	}); err != nil {
		return false, err
	}
	if !held {
		return false, errPullMergeReviewsOpen
	}
	return true, nil
}

// requireMergeGateRule refuses early auto-merge where GitHub would not wait
// for the merge gate, because it could then merge before reviews finish.
func requireMergeGateRule(ctx context.Context, provider pullMergeProvider, repository, branch string) error {
	authority, err := provider.RequiredCheckAuthority(ctx, repository, branch)
	if err != nil {
		return pullMergeProviderError(err, false)
	}
	if !requiresMergeGate(authority) {
		return core.Fail("github_merge_reviews_open", "GitHub isn’t set to require FireController’s review check on this PR’s base branch, so auto-merge could merge it before reviews finish. Close reviews first.", http.StatusConflict)
	}
	return nil
}

func requiresMergeGate(authority reviewprovider.RequiredCheckAuthority) bool {
	return authority.State == "complete" && slices.ContainsFunc(authority.Checks, func(check reviewprovider.RequiredCheck) bool {
		return check.Context == reviewprovider.MergeGateContext
	})
}

// Match the queue's Review closed badge, including completed/tapered lanes and
// obligations that keep a lane from counting as closed.
func pullMergeReviewClosed(item RoundProgressItem, channels []string) bool {
	if len(channels) == 0 || item.IncomingRoutesPending == nil || *item.IncomingRoutesPending > 0 {
		return false
	}
	for _, channel := range channels {
		i := slices.IndexFunc(item.Channels, func(lane RoundProgressChannel) bool { return lane.Channel == channel })
		if i < 0 {
			return false
		}
		lane := item.Channels[i]
		if !lane.Configured || !(lane.Closed || lane.Tapered || !lane.MaximumUnbounded && lane.Used >= lane.Maximum) ||
			lane.Pending > 0 || lane.RetainedAdjudicationPending || lane.FixesPending {
			return false
		}
	}
	return true
}

func (e *Engine) changePullMerge(ctx context.Context, scope core.Scope, number int64, input pullMergeRequest, key string) (state string, resultErr error) {
	binding, err := e.readPullMergeBinding(ctx, scope, number)
	if err != nil {
		return "", err
	}
	// Turning auto-merge off is always allowed: it only makes a merge less likely.
	early := false
	switch input.Action {
	case "merge":
		err = e.requirePullMergeClosure(ctx, scope, number, binding.channels)
	case "enable":
		early, err = e.requirePullMergeEnable(ctx, scope, number, input.HeadSHA, binding.channels)
	}
	if err != nil {
		return "", err
	}
	provider := e.pullMergeProviders[binding.capability]
	if provider == nil {
		return "", core.Fail("github_merge_unavailable", "This project has no configured GitHub write adapter.", http.StatusConflict)
	}
	if early {
		if err := requireMergeGateRule(ctx, provider, binding.repository, input.BaseRef); err != nil {
			return "", err
		}
	}
	lock := [2]int64{binding.repositoryID, number}
	if _, busy := e.pullMergeActive.LoadOrStore(lock, struct{}{}); busy {
		return "", core.Fail("github_merge_busy", "A merge action for this PR is already in progress.", http.StatusConflict)
	}
	defer e.pullMergeActive.Delete(lock)
	e.beginMergeWork()
	defer e.endDispatchWork()

	// An exact retry observes GitHub without repeating a possible effect.
	// Keep this reservation durable before the first provider write.
	first := false
	_, err = e.store.Mutate(ctx, scope, core.Mutation{
		Operation: "reviews.pull_merge", Target: strconv.FormatInt(number, 10), Key: key, Request: input,
	}, func(context.Context, *sql.Tx) (any, error) {
		first = true
		return pullMergeReceipt{Number: number, State: "reserved"}, nil
	})
	if err != nil {
		return "", err
	}
	target, err := provider.ReadPullMergeTarget(ctx, binding.repository, binding.repositoryID, number)
	if err != nil {
		return "", pullMergeProviderError(err, false)
	}
	pull := target.Pull
	unavailableAction := ""
	defer func() {
		// A completed GitHub action can outlive the requesting browser. The
		// retained pin prevents this refresh from overwriting newer source data.
		refresh, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		err := e.store.BackgroundWrite(refresh, func(ctx context.Context, tx *sql.Tx) error {
			return publishSourceRefreshStatus(ctx, tx, scope, binding.repositoryID, binding.pins, SourcePlan{Pull: pull, Repository: target.Repository}, nil, nil, unavailableAction)
		})
		if err != nil && resultErr == nil {
			resultErr = core.Fail("github_merge_refresh_failed", "GitHub confirmed the action. FireController could not refresh this PR yet.", http.StatusConflict)
		}
	}()
	if !pullMatchesMergeRequest(pull, input) {
		return "", pullMergeMoved(pull, input)
	}
	defer func() {
		// The press is over: nothing of an earlier one should run later.
		switch state {
		case "merged":
			e.forgetMerge(context.WithoutCancel(ctx), scope.ProjectID, number)
			e.mergeLanded(context.WithoutCancel(ctx), scope.ProjectID, number, input.BaseRef)
		case "armed":
			e.forgetMerge(context.WithoutCancel(ctx), scope.ProjectID, number)
		}
	}()
	if pull.Merged {
		return "merged", nil
	}
	if pull.State != "open" {
		return "", core.Fail("github_merge_closed", "This PR is closed on GitHub.", http.StatusConflict)
	}

	action := input.Action
	switch {
	case action == "disable" && pull.AutoMerge == nil:
		return "disarmed", nil
	case action == "enable" && pull.AutoMerge != nil:
		return "armed", nil
	case action == "enable" && pull.IsDraft != nil && *pull.IsDraft:
		return "", core.Fail("github_merge_draft", "Draft PRs can’t auto-merge. Mark the PR ready for review first.", http.StatusConflict)
	case !first && action == "merge":
		if request, found, err := e.mergeRequest(ctx, scope.ProjectID, number); err == nil && found && request.Head == input.HeadSHA && request.Base == input.BaseRef {
			if request.State == reviews.MergeWaiting {
				return "waiting", nil
			}
			return "", core.Fail("github_merge_dropped", request.Message, http.StatusConflict)
		}
		return "", pullMergeUnconfirmed()
	case !first:
		return "", pullMergeUnconfirmed()
	case action == "merge" && pull.AutoMerge != nil:
		return "", core.Fail("github_merge_armed", "Auto-merge is on, so GitHub merges this PR when its requirements pass.", http.StatusConflict)
	case action == "merge" && !pullMergeClean(pull):
		if err := pullMergeBlocked(pull); err != nil {
			return "", err
		}
		if e.mergeGateCovers(scope.ProjectID, pull.BaseRef) {
			// Another merge moved the branch, or GitHub made a new test merge:
			// the merge gate has to pass again before GitHub allows this one.
			return "waiting", e.holdMerge(ctx, scope, number, input)
		}
		if pull.MergeStateStatus == "BLOCKED" {
			return "", core.Fail("github_merge_blocked", "GitHub is blocking this merge. Open the PR on GitHub to see which check or approval it needs.", http.StatusConflict)
		}
		return "", core.Fail("github_merge_undecided", "GitHub is still working out whether this PR can merge. Try again in a moment.", http.StatusConflict)
	}

	apply := func(target reviewprovider.PullMergeTarget, action string) (reviewprovider.Pull, error) {
		check, err := e.readPullMergeBinding(ctx, scope, number)
		if err != nil {
			return reviewprovider.Pull{}, err
		}
		if binding.repositoryID != check.repositoryID || binding.repository != check.repository || binding.capability != check.capability {
			return reviewprovider.Pull{}, core.Fail("github_merge_changed", "This project’s GitHub settings changed while the merge was being prepared. Try again.", http.StatusConflict)
		}
		switch action {
		case "merge":
			// Also the fallback below: it never merges while reviews are open.
			err = e.requirePullMergeClosure(ctx, scope, number, check.channels)
		case "enable":
			var open bool
			if open, err = e.requirePullMergeEnable(ctx, scope, number, input.HeadSHA, check.channels); err == nil && open && !early {
				err = errPullMergeReviewsOpen // Reviews reopened since the branch rule was read.
			}
		}
		if err != nil {
			return reviewprovider.Pull{}, err
		}
		if action != "merge" {
			return provider.ChangePullMerge(ctx, target, action, key)
		}
		answered := e.mergeSending(scope.ProjectID, input.BaseRef)
		updated, err := provider.ChangePullMerge(ctx, target, action, key)
		answered(err)
		return updated, err
	}
	updated, err := apply(target, action)
	var refusal *reviewprovider.Error
	if action == "enable" && errors.As(err, &refusal) && refusal.Code == "github_merge_clean" && !refusal.OutcomeUnknown {
		fresh, readErr := provider.ReadPullMergeTarget(ctx, binding.repository, binding.repositoryID, number)
		if readErr != nil {
			return "", pullMergeProviderError(readErr, false)
		}
		pull = fresh.Pull
		if !pullMatchesMergeRequest(pull, input) {
			return "", pullMergeMoved(pull, input)
		}
		switch {
		case pull.Merged:
			return "merged", nil
		case pull.AutoMerge != nil:
			return "armed", nil
		case pull.State == "open" && pullMergeClean(pull):
			action = "merge"
			updated, err = apply(fresh, action)
		}
	}
	if err != nil {
		if errors.As(err, &refusal) && refusal.Code == "provider_unauthorized" && !refusal.OutcomeUnknown {
			unavailableAction = action
		}
		// A refusal means GitHub's state moved since the read above (for
		// example a regenerated test merge without its gate status yet), so
		// refresh what the queue shows instead of keeping the stale Ready.
		if errors.As(err, &refusal) && (refusal.OutcomeUnknown || refusal.Code == "github_merge_refused") && ctx.Err() == nil {
			if fresh, readErr := provider.ReadPullMergeTarget(ctx, binding.repository, binding.repositoryID, number); readErr == nil {
				pull = fresh.Pull
			}
		}
		if input.Action == "merge" && mergeRefusedByRecheck(err) && pullMatchesMergeRequest(pull, input) && e.mergeGateCovers(scope.ProjectID, pull.BaseRef) {
			return "waiting", e.holdMerge(ctx, scope, number, input)
		}
		return "", pullMergeProviderError(err, true)
	}
	pull = updated
	switch {
	case updated.Merged:
		return "merged", nil
	case action == "enable" && updated.AutoMerge != nil:
		return "armed", nil
	case action == "disable" && updated.State == "open" && updated.AutoMerge == nil:
		return "disarmed", nil
	default:
		return "", pullMergeUnknown()
	}
}

// pullMergeClean reports GitHub's own "mergeable now" states. UNSTABLE means
// only non-required checks are failing or pending and HAS_HOOKS only adds
// pre-receive hooks; GitHub refuses to arm auto-merge in both, as for CLEAN.
func pullMergeClean(pull reviewprovider.Pull) bool {
	switch pull.MergeStateStatus {
	case "CLEAN", "UNSTABLE", "HAS_HOOKS":
		return pull.Mergeability == "mergeable" && (pull.IsDraft == nil || !*pull.IsDraft)
	}
	return false
}

func pullMatchesMergeRequest(pull reviewprovider.Pull, input pullMergeRequest) bool {
	return pull.HeadSHA == input.HeadSHA && pull.BaseRef == input.BaseRef
}

// pullMergeMoved says what changed since the page the person pressed on.
func pullMergeMoved(pull reviewprovider.Pull, input pullMergeRequest) error {
	message := "This PR got new commits. Look at them, then try again."
	if pull.HeadSHA == input.HeadSHA {
		message = "This PR’s target branch changed from " + input.BaseRef + " to " + pull.BaseRef + ". Check that, then try again."
	}
	return core.Fail("github_merge_changed", message, http.StatusConflict)
}

// pullMergeBlocked names a problem that somebody has to fix on the PR itself.
// Any other block can be the merge gate's recheck, so it gives none.
func pullMergeBlocked(pull reviewprovider.Pull) error {
	switch {
	case pull.IsDraft != nil && *pull.IsDraft || pull.MergeStateStatus == "DRAFT":
		return core.Fail("github_merge_draft", "This PR is a draft. Mark it ready for review first.", http.StatusConflict)
	case pull.Mergeability == "conflicting" || pull.MergeStateStatus == "DIRTY":
		return core.Fail("github_merge_conflicts", "This PR has merge conflicts with "+pull.BaseRef+". Resolve them first.", http.StatusConflict)
	case pull.MergeStateStatus == "BEHIND":
		return core.Fail("github_merge_behind", "GitHub needs this PR brought up to date with "+pull.BaseRef+" first.", http.StatusConflict)
	}
	return nil
}

func pullMergeUnconfirmed() error {
	return core.Fail("github_merge_unconfirmed", "GitHub’s current state leaves the earlier action unconfirmed. Check this PR before starting a new action.", http.StatusConflict)
}

func pullMergeUnknown() error {
	return &core.Error{
		Code: "github_merge_outcome_unknown", Message: "GitHub did not confirm the action. Retry to check its current state.",
		Status: http.StatusConflict, Details: map[string]bool{"outcome_unknown": true},
	}
}

func pullMergeProviderError(err error, mutation bool) error {
	var failure *reviewprovider.Error
	if !errors.As(err, &failure) {
		return err
	}
	switch {
	case mutation && failure.OutcomeUnknown:
		return pullMergeUnknown()
	case failure.Code == "provider_unauthorized":
		return core.Fail("github_merge_permission", "The configured GitHub credential does not have permission for this action.", http.StatusForbidden)
	case failure.Code == "github_merge_no_method":
		return core.Fail(failure.Code, failure.Message, http.StatusConflict)
	case failure.Code == "github_merge_refused":
		// Carries GitHub's own reason so the person can act on it.
		message := failure.Message
		if strings.Contains(message, `"`+reviewprovider.MergeGateContext+`" is expected`) {
			message += " GitHub regenerated this PR's test merge and the review gate has not republished on it yet; it does within about a minute. Try again shortly."
		}
		return core.Fail(failure.Code, message, http.StatusConflict)
	default:
		return core.Fail("github_merge_refused", "GitHub did not accept this action. Check the PR and repository merge settings on GitHub.", http.StatusConflict)
	}
}
