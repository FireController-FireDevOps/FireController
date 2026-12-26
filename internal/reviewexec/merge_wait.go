package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

const (
	// mergeWaitLimit covers several merges in a row, each of which makes the
	// gate prove the others again.
	mergeWaitLimit = 30 * time.Minute
	// mergeWaitGitHubLag is how long GitHub may still block a PR after the
	// merge gate passed before something else must be holding it.
	mergeWaitGitHubLag = 3 * time.Minute
)

// MergeGateState is what one full gate pass decided for a PR it judges.
type MergeGateState struct {
	Head, Base string
	Approved   bool
	// Refused says what is wrong with the PR; the gate won't pass until
	// somebody acts. Holding says what a pass still waits for.
	Refused, Holding string
}

// mergeGates is what the engine knows about the merge gate of each project
// that has one. The stored record holds what must survive a restart.
type mergeGates struct {
	mu       sync.Mutex
	projects map[string]*mergeGateWatch
}

type mergeGateWatch struct {
	branch string
	states map[int64]MergeGateState
	// busyUntil asks for full passes while a recheck runs.
	busyUntil time.Time
	waiting   bool
	// landed is when FireController last merged a PR here, or last asked GitHub
	// to. A pass that began earlier judged the branch as it was before.
	landed time.Time
	// approvedSince is when a waiting merge first saw the gate pass.
	approvedSince map[string]time.Time
}

// WatchMergeGate names the branch a project's merge gate covers. Without it a
// Merge press never waits, because nothing would finish the wait.
func (e *Engine) WatchMergeGate(project, branch string) {
	e.mergeGates.mu.Lock()
	defer e.mergeGates.mu.Unlock()
	if e.mergeGates.projects == nil {
		e.mergeGates.projects = map[string]*mergeGateWatch{}
	}
	// A merge can have been waiting when the last process stopped.
	e.mergeGates.projects[project] = &mergeGateWatch{branch: branch, waiting: true, approvedSince: map[string]time.Time{}}
}

func (e *Engine) mergeGateCovers(project, branch string) bool {
	e.mergeGates.mu.Lock()
	defer e.mergeGates.mu.Unlock()
	watch := e.mergeGates.projects[project]
	return watch != nil && watch.branch == branch
}

// MergeGateBusy reports a waiting merge or a running recheck, for which the
// gate should run a full pass now instead of at its next scheduled time.
func (e *Engine) MergeGateBusy(project string) bool {
	e.mergeGates.mu.Lock()
	defer e.mergeGates.mu.Unlock()
	watch := e.mergeGates.projects[project]
	return watch != nil && (watch.waiting || time.Now().Before(watch.busyUntil))
}

// MergeGateWithdrawn records that the gate took these PRs' approvals back only
// because their comparison moved, so their rows say Rechecking until it decides.
func (e *Engine) MergeGateWithdrawn(ctx context.Context, project string, numbers []int64) error {
	now := time.Now()
	e.mergeGates.mu.Lock()
	watch := e.mergeGates.projects[project]
	checks := map[int64]reviews.MergeRecheck{}
	if watch != nil {
		for _, number := range numbers {
			if state, ok := watch.states[number]; ok && state.Approved {
				checks[number] = reviews.MergeRecheck{Head: state.Head, Base: state.Base, Since: now}
				state.Approved = false
				watch.states[number] = state
			}
		}
		if len(checks) > 0 {
			watch.busyUntil = now.Add(reviews.MergeRecheckLimit)
		}
	}
	e.mergeGates.mu.Unlock()
	if len(checks) == 0 {
		return nil
	}
	return e.changeMergeRecord(ctx, project, func(record *reviews.MergeRecord) {
		for number, check := range checks {
			record.Rechecking[number] = check
		}
	})
}

// mergeSending runs just before any merge goes to GitHub. It can land
// well before the answer comes back, or without one. The returned function
// takes GitHub's answer: a clear refusal moved nothing, so it must not hold
// other waiting merges back.
func (e *Engine) mergeSending(project, base string) (answered func(error)) {
	e.mergeGates.mu.Lock()
	defer e.mergeGates.mu.Unlock()
	watch := e.mergeGates.projects[project]
	if watch == nil || watch.branch != base {
		return func(error) {}
	}
	before, sent := watch.landed, time.Now()
	watch.landed = sent
	return func(err error) {
		var failure *reviewprovider.Error
		if !errors.As(err, &failure) || failure.OutcomeUnknown || strings.Contains(failure.Message, "Base branch was modified") {
			return
		}
		e.mergeGates.mu.Lock()
		defer e.mergeGates.mu.Unlock()
		if watch.landed.Equal(sent) { // Otherwise another merge was sent since.
			watch.landed = before
		}
	}
}

// branchMovedSince says a pass that began at started may have judged the branch
// before another merge landed on it.
func (e *Engine) branchMovedSince(project string, started time.Time) bool {
	e.mergeGates.mu.Lock()
	defer e.mergeGates.mu.Unlock()
	watch := e.mergeGates.projects[project]
	return watch != nil && started.Before(watch.landed)
}

// mergeLanded runs after FireController merged a PR: the branch moved, so every
// other approval on it is about to be withdrawn. Saying so now keeps the other
// rows from offering a Ready that GitHub would refuse.
func (e *Engine) mergeLanded(ctx context.Context, project string, merged int64, base string) {
	e.mergeGates.mu.Lock()
	var numbers []int64
	if watch := e.mergeGates.projects[project]; watch != nil && watch.branch == base {
		watch.landed = time.Now()
		for number, state := range watch.states {
			if number != merged && state.Base == base {
				numbers = append(numbers, number)
			}
		}
	}
	e.mergeGates.mu.Unlock()
	if err := e.MergeGateWithdrawn(ctx, project, numbers); err != nil {
		slog.WarnContext(ctx, "could not mark PRs as rechecking after a merge", "project_id", project, "pull", merged, "error", err)
	}
	e.wakeMergeGate()
}

// MergeGateChecked takes the result of a full gate pass that began at started,
// updates the Rechecking labels and moves the waiting merges on. A failed pass
// has nil states: it can only let a wait run out.
func (e *Engine) MergeGateChecked(ctx context.Context, project string, started time.Time, states map[int64]MergeGateState) error {
	// Cleared before the read, so a press from here on sets it again.
	e.setMergesWaiting(project, false)
	left := true
	defer func() {
		if left {
			e.setMergesWaiting(project, true)
		}
	}()
	if states != nil {
		if err := e.settleRechecks(ctx, project, started, states); err != nil {
			return err
		}
	}
	record, err := e.readMergeRecord(ctx, project)
	if err != nil {
		return err
	}
	type waiting struct {
		number  int64
		request reviews.StoredMergeRequest
	}
	var queue []waiting
	for number, request := range record.Requests {
		if request.State == reviews.MergeWaiting {
			queue = append(queue, waiting{number, request})
		}
	}
	slices.SortFunc(queue, func(a, b waiting) int { return a.request.RequestedAt.Compare(b.request.RequestedAt) })
	left = false
	for i, w := range queue {
		// A pass that began before the press, or before another merge, may have
		// judged older facts.
		if states != nil && (started.Before(w.request.RequestedAt) || e.branchMovedSince(project, started)) {
			left = true
			continue
		}
		done, merged := e.advanceMerge(ctx, project, w.number, w.request, started, states)
		if merged {
			// The others need a fresh pass on the moved branch first.
			left = left || i < len(queue)-1
			return nil
		}
		left = left || !done
	}
	return nil
}

func (e *Engine) setMergesWaiting(project string, waiting bool) {
	e.mergeGates.mu.Lock()
	defer e.mergeGates.mu.Unlock()
	if watch := e.mergeGates.projects[project]; watch != nil {
		watch.waiting = waiting
	}
}

func (e *Engine) settleRechecks(ctx context.Context, project string, started time.Time, states map[int64]MergeGateState) error {
	now := time.Now()
	e.mergeGates.mu.Lock()
	watch := e.mergeGates.projects[project]
	if watch == nil {
		e.mergeGates.mu.Unlock()
		return nil
	}
	before := watch.states
	watch.states = maps.Clone(states)
	e.mergeGates.mu.Unlock()
	running := false
	settle := func(record *reviews.MergeRecord) {
		running = false
		for number, state := range states {
			// Still about the same version: a hold with nothing wrong is a recheck.
			if old := before[number]; old.Approved && !state.Approved && old.Head == state.Head && old.Base == state.Base {
				record.Rechecking[number] = reviews.MergeRecheck{Head: state.Head, Base: state.Base, Since: started}
			}
		}
		for number, check := range record.Rechecking {
			if check.Since.After(started) {
				running = true // A merge landed during this pass, which judged the branch before it.
				continue
			}
			state, judged := states[number]
			if !judged || state.Approved || state.Refused != "" || state.Head != check.Head || state.Base != check.Base ||
				now.Sub(check.Since) >= reviews.MergeRecheckLimit {
				delete(record.Rechecking, number)
				continue
			}
			running = true
		}
	}
	// Most passes change nothing, so look before taking the writer.
	record, err := e.readMergeRecord(ctx, project)
	if err != nil {
		return err
	}
	had := len(record.Rechecking)
	settle(&record)
	if had != 0 || running {
		if err := e.changeMergeRecord(ctx, project, settle); err != nil {
			return err
		}
	}
	if !running {
		e.mergeGates.mu.Lock()
		watch.busyUntil = time.Time{}
		e.mergeGates.mu.Unlock()
	}
	return nil
}

func (e *Engine) readMergeRecord(ctx context.Context, project string) (record reviews.MergeRecord, err error) {
	err = e.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		record, err = reviews.ReadMergeRecord(ctx, tx, project)
		return err
	})
	return record, err
}

func (e *Engine) changeMergeRecord(ctx context.Context, project string, edit func(*reviews.MergeRecord)) error {
	scope := core.Scope{ProjectID: project, PrincipalID: "service-merge-gate"}
	return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return reviews.ChangeMergeRecord(ctx, tx, scope, time.Now(), edit)
	})
}

// holdMerge keeps a Merge press until the gate passes. The sign-in is retained
// by its credential's ID, never its secret, and must still be able to change
// the project when the merge happens.
func (e *Engine) holdMerge(ctx context.Context, scope core.Scope, number int64, input pullMergeRequest) error {
	now := time.Now()
	err := e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		credential, err := e.store.AuthenticatedCredentialID(ctx, tx, scope)
		if err != nil {
			return err
		}
		if _, err := e.store.ProjectRequesterScope(ctx, tx, scope.ProjectID, scope.PrincipalID, scope.WorkerID, credential); err != nil {
			return err
		}
		return reviews.ChangeMergeRecord(ctx, tx, scope, now, func(record *reviews.MergeRecord) {
			if old, ok := record.Requests[number]; ok && old.State == reviews.MergeWaiting && old.Head == input.HeadSHA && old.Base == input.BaseRef {
				return // Pressing again neither restarts the limit nor loses the place.
			}
			record.Requests[number] = reviews.StoredMergeRequest{
				ID: core.NewID("merge_wait"), Head: input.HeadSHA, Base: input.BaseRef, State: reviews.MergeWaiting,
				RequestedAt: now, ExpiresAt: now.Add(mergeWaitLimit),
				Actor: scope.PrincipalID, Worker: scope.WorkerID, Credential: credential,
			}
		})
	})
	if err != nil {
		return err
	}
	e.setMergesWaiting(scope.ProjectID, true)
	slog.InfoContext(ctx, "merge waits for the merge gate", "project_id", scope.ProjectID, "pull", number, "head", input.HeadSHA)
	e.wakeMergeGate()
	return nil
}

func (e *Engine) mergeRequest(ctx context.Context, project string, number int64) (reviews.StoredMergeRequest, bool, error) {
	record, err := e.readMergeRecord(ctx, project)
	request, found := record.Requests[number]
	return request, found, err
}

// forgetMerge removes a PR's request once another action replaced or finished it.
func (e *Engine) forgetMerge(ctx context.Context, project string, number int64) {
	_, found, err := e.mergeRequest(ctx, project, number)
	if err == nil && found {
		err = e.changeMergeRecord(ctx, project, func(record *reviews.MergeRecord) { delete(record.Requests, number) })
	}
	if err != nil {
		slog.WarnContext(ctx, "could not clear a finished merge request", "project_id", project, "pull", number, "error", err)
	}
}

// cancelMerge drops a waiting merge, or clears the note about a dropped one.
func (e *Engine) cancelMerge(ctx context.Context, scope core.Scope, number int64, input pullMergeRequest, key string) (string, error) {
	var repository int64
	if err := e.store.ReadForWrite(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, scope.ProjectID).Scan(&repository)
	}); err != nil {
		return "", err
	}
	lock := [2]int64{repository, number}
	if _, busy := e.pullMergeActive.LoadOrStore(lock, struct{}{}); busy {
		return "", core.Fail("github_merge_busy", "GitHub is merging this PR right now, so it’s too late to cancel.", http.StatusConflict)
	}
	defer e.pullMergeActive.Delete(lock)
	_, err := e.store.Mutate(ctx, scope, core.Mutation{
		Operation: "reviews.pull_merge", Target: strconv.FormatInt(number, 10), Key: key, Request: input,
	}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		found := false
		if err := reviews.ChangeMergeRecord(ctx, tx, scope, time.Now(), func(record *reviews.MergeRecord) {
			_, found = record.Requests[number]
			delete(record.Requests, number)
		}); err != nil {
			return nil, err
		}
		if !found {
			return nil, core.Fail("github_merge_not_waiting", "No merge is waiting for this PR any more.", http.StatusConflict)
		}
		return pullMergeReceipt{Number: number, State: "cancelled"}, nil
	})
	if err != nil {
		return "", err
	}
	slog.InfoContext(ctx, "waiting merge cancelled", "project_id", scope.ProjectID, "pull", number)
	return "cancelled", nil
}

// advanceMerge moves one waiting merge on: it merges, drops the request with
// its reason, or leaves it waiting. An unreadable answer always waits.
func (e *Engine) advanceMerge(ctx context.Context, project string, number int64, request reviews.StoredMergeRequest, started time.Time, states map[int64]MergeGateState) (done, merged bool) {
	state, judged := states[number]
	drop := func(reason string) (bool, bool) {
		reason = "Not merged. " + reason
		if err := e.changeMergeRecord(ctx, project, func(record *reviews.MergeRecord) {
			if held, ok := record.Requests[number]; ok && held.ID == request.ID {
				held.State, held.Message, held.SettledAt = reviews.MergeDropped, reason, time.Now()
				record.Requests[number] = held
			}
		}); err != nil {
			slog.WarnContext(ctx, "could not drop a waiting merge", "project_id", project, "pull", number, "error", err)
			return false, false
		}
		e.forgetApproval(project, request.ID)
		slog.WarnContext(ctx, "waiting merge dropped", "project_id", project, "pull", number, "head", request.Head, "reason", reason)
		return true, false
	}
	if !time.Now().Before(request.ExpiresAt) {
		reason := "The recheck didn’t finish within 30 minutes."
		if state.Holding != "" {
			reason += " It was still waiting on this: " + sentence(state.Holding)
		}
		return drop(reason)
	}
	if states == nil {
		return false, false
	}

	var scope core.Scope
	err := e.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		scope, err = e.store.ProjectRequesterScope(ctx, tx, project, request.Actor, request.Worker, request.Credential)
		return err
	})
	var refusal *core.Error
	if errors.As(err, &refusal) && (refusal.Status == http.StatusForbidden || refusal.Status == http.StatusUnauthorized) {
		return drop("The sign-in that asked for this merge can no longer change this project.")
	}
	if err != nil {
		return false, false
	}
	binding, err := e.readPullMergeBinding(ctx, scope, number)
	if errors.As(err, &refusal) && refusal.Code == "github_merge_unenrolled" {
		return drop("This PR is no longer in the review queue.")
	}
	if err != nil {
		return false, false
	}
	provider := e.pullMergeProviders[binding.capability]
	if provider == nil {
		return drop("This project has no GitHub login that can merge.")
	}

	lock := [2]int64{binding.repositoryID, number}
	if _, busy := e.pullMergeActive.LoadOrStore(lock, struct{}{}); busy {
		return false, false
	}
	defer e.pullMergeActive.Delete(lock)
	e.beginMergeWork()
	defer e.endDispatchWork()
	// Cancelled or replaced since it was listed.
	if held, found, err := e.mergeRequest(ctx, project, number); err != nil || !found || held.ID != request.ID || held.State != reviews.MergeWaiting {
		return err == nil, false
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	target, err := provider.ReadPullMergeTarget(ctx, binding.repository, binding.repositoryID, number)
	if err != nil {
		return false, false
	}
	pull := target.Pull
	finish := func() {
		e.publishMergeTarget(ctx, scope, binding, target.Repository, pull, "")
		e.forgetMerge(context.WithoutCancel(ctx), project, number)
		e.forgetApproval(project, request.ID)
		e.mergeLanded(context.WithoutCancel(ctx), project, number, request.Base)
	}
	// This read also confirms a merge whose answer from GitHub was lost.
	if pull.Merged {
		finish()
		return true, true
	}
	if reason := mergeStopped(pull, request); reason != "" {
		e.publishMergeTarget(ctx, scope, binding, target.Repository, pull, "")
		return drop(reason)
	}
	err = e.requirePullMergeClosure(ctx, scope, number, binding.channels)
	if errors.Is(err, errPullMergeReviewsOpen) {
		return drop("Its reviews are open again. Finish them, then press Merge.")
	}
	if err != nil || !judged || state.Head != request.Head || state.Base != request.Base {
		return false, false
	}
	// Somebody can have merged another PR directly while this one was read. The
	// gate's answer is then too old to merge on, or to drop the request on.
	if e.branchMovedSince(project, started) {
		return false, false
	}
	if state.Refused != "" {
		return drop(sentence(state.Refused))
	}
	if !state.Approved {
		e.forgetApproval(project, request.ID)
		return false, false
	}
	if !pullMergeClean(pull) {
		if e.approvedFor(project, request.ID) < mergeWaitGitHubLag {
			return false, false
		}
		e.publishMergeTarget(ctx, scope, binding, target.Repository, pull, "")
		return drop("FireController’s recheck passed, but GitHub still blocks the merge. Open the PR on GitHub to see what it needs.")
	}
	// It counts as landed from here: GitHub can merge it and the answer be lost.
	answered := e.mergeSending(project, request.Base)
	updated, err := provider.ChangePullMerge(ctx, target, "merge", request.ID)
	answered(err)
	if err != nil {
		var failure *reviewprovider.Error
		if !errors.As(err, &failure) || failure.OutcomeUnknown || mergeRefusedByRecheck(err) {
			return false, false // The next pass reads GitHub before trying again.
		}
		unavailable := ""
		if failure.Code == "provider_unauthorized" {
			unavailable = "merge"
		}
		e.publishMergeTarget(ctx, scope, binding, target.Repository, pull, unavailable)
		return drop(pullMergeProviderError(err, true).Error())
	}
	if !updated.Merged {
		return false, false
	}
	pull = updated
	finish()
	slog.InfoContext(ctx, "waiting merge done", "project_id", project, "pull", number, "head", request.Head)
	return true, true
}

// mergeStopped says why the PR can no longer be merged as it was asked for.
func mergeStopped(pull reviewprovider.Pull, request reviews.StoredMergeRequest) string {
	switch {
	case pull.HeadSHA != request.Head:
		return "The PR got new commits after you pressed Merge."
	case pull.BaseRef != request.Base:
		return "The PR’s target branch changed from " + request.Base + " to " + pull.BaseRef + "."
	case pull.State != "open":
		return "The PR was closed on GitHub."
	case pull.AutoMerge != nil:
		return "Auto-merge was turned on instead, so GitHub merges this PR when its requirements pass."
	}
	if err := pullMergeBlocked(pull); err != nil {
		return err.Error()
	}
	return ""
}

// approvedFor is how long the gate has kept passing while GitHub still blocks.
func (e *Engine) approvedFor(project, id string) time.Duration {
	e.mergeGates.mu.Lock()
	defer e.mergeGates.mu.Unlock()
	watch := e.mergeGates.projects[project]
	if watch == nil {
		return 0
	}
	since, ok := watch.approvedSince[id]
	if !ok {
		since = time.Now()
		watch.approvedSince[id] = since
	}
	return time.Since(since)
}

func (e *Engine) forgetApproval(project, id string) {
	e.mergeGates.mu.Lock()
	defer e.mergeGates.mu.Unlock()
	if watch := e.mergeGates.projects[project]; watch != nil {
		delete(watch.approvedSince, id)
	}
}

// publishMergeTarget refreshes the row with what GitHub just said. A miss is
// harmless: the regular source refresh reads it again.
func (e *Engine) publishMergeTarget(ctx context.Context, scope core.Scope, binding pullMergeBinding, repository reviewprovider.Repository, pull reviewprovider.Pull, unavailable string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return publishSourceRefreshStatus(ctx, tx, scope, binding.repositoryID, binding.pins, SourcePlan{Pull: pull, Repository: repository}, nil, nil, unavailable)
	}); err != nil {
		slog.WarnContext(ctx, "could not refresh a PR after its waiting merge", "project_id", scope.ProjectID, "pull", pull.Number, "error", err)
	}
}

// mergeRefusedByRecheck reports GitHub refusals that a finished recheck clears:
// the gate's check is missing from a new test merge, or the branch just moved.
func mergeRefusedByRecheck(err error) bool {
	var failure *reviewprovider.Error
	return errors.As(err, &failure) && failure.Code == "github_merge_refused" && !failure.OutcomeUnknown &&
		(strings.Contains(failure.Message, `"`+reviewprovider.MergeGateContext+`" is expected`) || strings.Contains(failure.Message, "Base branch was modified"))
}

// sentence makes the gate's status wording stand on its own.
func sentence(text string) string {
	if text == "" {
		return ""
	}
	return strings.ToUpper(text[:1]) + strings.TrimSuffix(text[1:], ".") + "."
}
