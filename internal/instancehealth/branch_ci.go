package instancehealth

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// branchCIKind is a watched branch whose head CI is red: something merged or
// pushed there broke it, and every PR based on it inherits the break. The
// branches are each project's own setting (core.WatchedBranches); see
// docs/instance-health.md#watched-branch-ci.
const branchCIKind = "branch_ci_failed"

// A red branch is a warning to the operators at once and pushed once it has
// stayed red this long, so a flaky check rerun green inside it stays quiet.
const branchCIEscalate = time.Hour

// BranchCIReader reads repository identity, a branch head, that commit's CI and its Actions runs.
// The GitHub source reader of the project's review capability provides all.
type BranchCIReader interface {
	BranchRepository(ctx context.Context, repository string) (reviewprovider.Repository, error)
	BranchHead(ctx context.Context, repository, branch string) (string, error)
	CIResults(ctx context.Context, repository, head string) (reviewprovider.CIResultInventory, error)
	ActionsRunsForHead(ctx context.Context, repository string, repositoryID int64, head string) (reviewprovider.ActionsHeadInventory, error)
}

// Production readers bind the observation to their selected execution
// configuration. Recheck that binding inside the verdict transaction.
type branchBindingReader interface {
	BranchBindingCurrent(context.Context, *sql.Tx, string) (bool, error)
}

// ownChecks keeps only the check runs of the branch's own CI: Actions runs
// triggered by a push to it. Everything else GitHub files under the head is
// left out by construction, whatever its kind: workflow_run callbacks of PRs
// (filed under the default branch head), GitHub-managed dynamic runs such as
// Automatic Dependency Submission failing on a registry 429 (FireMUD develop,
// 12 Dec 2026), other apps' check runs and any kind GitHub adds later.
// Commit statuses stay: a project posts them on purpose.
func ownChecks(inv reviewprovider.CIResultInventory, runs reviewprovider.ActionsHeadInventory, branch string) (reviewprovider.CIResultInventory, map[int64]reviewprovider.ActionsHeadRun, bool) {
	push := map[int64]reviewprovider.ActionsHeadRun{}
	for _, r := range runs.Runs {
		if r.Event == "push" && r.HeadBranch == branch {
			if prior, found := push[r.CheckSuiteID]; found && prior.WorkflowID != r.WorkflowID {
				return reviewprovider.CIResultInventory{}, nil, false
			}
			if prior, found := push[r.CheckSuiteID]; !found || newerBranchRun(r, prior) {
				push[r.CheckSuiteID] = r
			}
		}
	}
	checks := make([]reviewprovider.CICheckRun, 0, len(inv.Checks))
	for _, c := range inv.Checks {
		if _, found := push[c.SuiteID]; found {
			checks = append(checks, c)
		}
	}
	inv.Checks = checks
	return inv, push, true
}

// A push without branch attribution cannot prove a watched branch failed,
// but it also cannot be treated as a different branch when proving recovery.
func hasUnattributedBranchPush(runs reviewprovider.ActionsHeadInventory) bool {
	for _, run := range runs.Runs {
		if run.Event == "push" && run.HeadBranch == "" {
			return true
		}
	}
	return false
}

// Confirm only candidate green observations with one more bounded inventory
// read. A rerun can move the selected workflow attempt without moving the SHA.
func confirmGreenBranchAttempts(ctx context.Context, reader BranchCIReader, repository string, repositoryID int64, head, branch string, used map[int64]reviewprovider.ActionsHeadRun) bool {
	runs, err := reader.ActionsRunsForHead(ctx, repository, repositoryID, head)
	if err != nil || runs.RepositoryID != repositoryID || !strings.EqualFold(runs.Repository, repository) ||
		runs.HeadSHA != head || hasUnattributedBranchPush(runs) {
		return false
	}
	_, current, bound := ownChecks(reviewprovider.CIResultInventory{}, runs, branch)
	return bound && maps.EqualFunc(selectedBranchAttempts(used), selectedBranchAttempts(current), sameBranchAttempt)
}

// Confirm red Actions evidence independently per selected workflow. A queued
// rerun invalidates that workflow's older checks, not a stable companion failure.
func confirmRedBranchAttempts(ctx context.Context, reader BranchCIReader, repository string, repositoryID int64, head, branch string, used map[int64]reviewprovider.ActionsHeadRun, inv reviewprovider.CIResultInventory, qualified map[int64]reviewprovider.ActionsHeadRun) (reviewprovider.CIResultInventory, map[int64]reviewprovider.ActionsHeadRun, bool) {
	if used == nil {
		return inv, qualified, false
	}
	readCurrent := func() (map[branchAttemptKey]reviewprovider.ActionsHeadRun, bool) {
		runs, err := reader.ActionsRunsForHead(ctx, repository, repositoryID, head)
		if err == nil && runs.RepositoryID == repositoryID && strings.EqualFold(runs.Repository, repository) && runs.HeadSHA == head {
			if _, bound, ok := ownChecks(reviewprovider.CIResultInventory{}, runs, branch); ok {
				return selectedBranchAttempts(bound), hasUnattributedBranchPush(runs)
			}
		}
		return nil, true
	}
	current, changed := readCurrent()
	previous := selectedBranchAttempts(used)
	for key := range current {
		if _, known := previous[key]; !known {
			changed = true
		}
	}
	type driftedAttempt struct {
		key branchAttemptKey
		run reviewprovider.ActionsHeadRun
	}
	drifted := map[int64]driftedAttempt{}
	for suite, run := range used {
		key := branchAttemptKey{workflow: run.WorkflowID}
		if key.workflow <= 0 {
			key.fallbackSuite = suite
		}
		confirmed, ok := current[key]
		prior := previous[key]
		if ok && sameBranchAttempt(prior, confirmed) {
			continue
		}
		changed = true
		priorVersion := prior.UpdatedAt
		prior.UpdatedAt = confirmed.UpdatedAt
		if _, qualifiedSuite := qualified[suite]; ok && qualifiedSuite && run.CheckSuiteID == confirmed.CheckSuiteID && confirmed.RunAttempt == 1 &&
			confirmed.UpdatedAt.After(priorVersion) && sameBranchAttempt(prior, confirmed) {
			drifted[suite] = driftedAttempt{key, confirmed}
			continue
		}
		delete(qualified, suite)
	}
	if len(drifted) > 0 {
		// A later version of the same first attempt may still have exact red
		// jobs. Require matching fresh check rows and fence them with another
		// read of the same run version; no status-only or aggregate proof.
		type identity struct{ suite, check int64 }
		fresh := map[identity]reviewprovider.CICheckRun{}
		inventory, err := reader.CIResults(ctx, repository, head)
		if err == nil && inventory.HeadSHA == head && strings.EqualFold(inventory.Repository, repository) {
			for _, row := range inventory.Checks {
				fresh[identity{row.SuiteID, row.ID}] = row
			}
		}
		var rechecked map[branchAttemptKey]reviewprovider.ActionsHeadRun
		if len(fresh) > 0 {
			rechecked, _ = readCurrent()
		}
		retained := map[int64]bool{}
		inv.Checks = slices.DeleteFunc(inv.Checks, func(row reviewprovider.CICheckRun) bool {
			drift, needsCheck := drifted[row.SuiteID]
			if !needsCheck {
				return false
			}
			check, found := fresh[identity{row.SuiteID, row.ID}]
			latest, current := rechecked[drift.key]
			if !current || !sameBranchAttempt(drift.run, latest) || !found ||
				row.Name != check.Name || row.AppID != check.AppID || row.HeadSHA != check.HeadSHA ||
				!row.StartedAt.Equal(check.StartedAt) || !row.CompletedAt.Equal(check.CompletedAt) ||
				row.Status != "completed" || !branchFailure(row.Conclusion) ||
				!sameIndexedBranchResult(row, check) {
				return true
			}
			retained[row.SuiteID] = true
			return false
		})
		for suite := range drifted {
			if !retained[suite] {
				delete(qualified, suite)
			}
		}
	}
	if changed {
		inv.Checks = slices.DeleteFunc(inv.Checks, func(c reviewprovider.CICheckRun) bool {
			_, retained := qualified[c.SuiteID]
			return !retained
		})
	}
	return inv, qualified, changed
}

// External commit statuses can move independently of Actions attempts and
// the branch SHA. Reconfirm even an empty status set: a new context may
// have appeared while the branch and its Actions runs stayed unchanged.
func confirmGreenBranchStatuses(ctx context.Context, reader BranchCIReader, repository, head string, used []reviewprovider.CICommitStatus, indexed, qualified []reviewprovider.CICheckRun, workflows map[int64]reviewprovider.ActionsHeadRun) bool {
	current, err := reader.CIResults(ctx, repository, head)
	if err != nil || current.HeadSHA != head || !strings.EqualFold(current.Repository, repository) {
		return false
	}
	selected := map[int64]reviewprovider.ActionsHeadRun{}
	for _, run := range selectedBranchAttempts(workflows) {
		selected[run.CheckSuiteID] = run
	}
	type checkKey struct{ suite, id int64 }
	previous := map[checkKey]reviewprovider.CICheckRun{}
	for _, check := range indexed {
		previous[checkKey{check.SuiteID, check.ID}] = check
	}
	exact := map[checkKey]reviewprovider.CICheckRun{}
	evidence := reviewprovider.CIResultInventory{Statuses: current.Statuses}
	for _, check := range qualified {
		if run, ok := selected[check.SuiteID]; ok && run.RunAttempt > 1 {
			exact[checkKey{check.SuiteID, check.ID}] = check
			evidence.Checks = append(evidence.Checks, check)
		}
	}
	for _, check := range current.Checks {
		run, known := selected[check.SuiteID]
		if !known {
			continue
		}
		identity := checkKey{check.SuiteID, check.ID}
		before, seen := previous[identity]
		if q, known := exact[identity]; known &&
			(!seen || !sameIndexedBranchResult(before, check)) &&
			!sameIndexedBranchResult(q, check) {
			return false
		}
		if check.Status != "completed" && (!seen || before.Status == "completed") ||
			run.RunAttempt <= 1 && (check.Conclusion == "stale" || branchFailure(check.Conclusion)) &&
				(!seen || before.Status != check.Status || before.Conclusion != check.Conclusion) {
			return false
		}
		if run.RunAttempt <= 1 {
			evidence.Checks = append(evidence.Checks, check)
		}
	}
	verdict := verdictOf(evidence, selected)
	return verdict.passed && !verdict.pending && len(verdict.failed) == 0 &&
		maps.EqualFunc(latestBranchStatuses(used), latestBranchStatuses(current.Statuses), sameBranchStatus)
}

func sameIndexedBranchResult(a, b reviewprovider.CICheckRun) bool {
	return a.Status == b.Status && a.Conclusion == b.Conclusion
}

func sameBranchStatus(a, b reviewprovider.CICommitStatus) bool {
	return a.ID == b.ID && a.State == b.State && a.UpdatedAt.Equal(b.UpdatedAt)
}

type branchStatusOnlyReader interface {
	CIStatuses(context.Context, string, string) (reviewprovider.CIResultInventory, error)
}

// Only an independently complete status inventory can replace missing check
// evidence, and it may only contribute red status facts.
func branchCIWithStatusFallback(ctx context.Context, reader BranchCIReader, repository, head string) (reviewprovider.CIResultInventory, bool, error) {
	inv, err := reader.CIResults(ctx, repository, head)
	if err == nil || ctx.Err() != nil {
		return inv, false, err
	}
	var source *reviewprovider.Error
	statusReader, ok := reader.(branchStatusOnlyReader)
	if !ok || !errors.As(err, &source) || (source.Code != "provider_unavailable" &&
		source.Code != "provider_inventory_incomplete" && source.Code != "provider_observation_changed") {
		return inv, false, err
	}
	inv, err = statusReader.CIStatuses(ctx, repository, head)
	inv.Checks = nil
	return inv, true, err
}

// Red may publish only failures that were observed and are still current.
// Ignore newly discovered contexts until the next poll, and never discard
// an independently confirmed Actions failure on a status-source error.
func confirmRedBranchStatuses(ctx context.Context, reader BranchCIReader, repository, head string, inv reviewprovider.CIResultInventory, requireComplete bool) (reviewprovider.CIResultInventory, bool, []reviewprovider.CICheckRun) {
	used := latestBranchStatuses(inv.Statuses)
	hasFailure := false
	for _, status := range used {
		hasFailure = hasFailure || failedBranchStatus(status)
	}
	if !hasFailure && !requireComplete {
		return inv, false, nil
	}
	current, statusOnly, err := branchCIWithStatusFallback(ctx, reader, repository, head)
	var fresh map[string]reviewprovider.CICommitStatus
	var checks []reviewprovider.CICheckRun
	if err == nil && current.HeadSHA == head && strings.EqualFold(current.Repository, repository) {
		fresh = latestBranchStatuses(current.Statuses)
		if !statusOnly {
			checks = current.Checks
			if checks == nil {
				checks = []reviewprovider.CICheckRun{} // a successful empty check inventory
			}
		}
	}
	changed := fresh == nil
	for key, status := range fresh {
		previous, known := used[key]
		if (status.State == "pending" || failedBranchStatus(status)) && (!known || !sameBranchStatus(previous, status)) {
			changed = true
			break
		}
	}
	inv.Statuses = nil
	for key, status := range used {
		if failedBranchStatus(status) {
			if confirmed, ok := fresh[key]; !ok || !sameBranchStatus(status, confirmed) {
				changed = true
				continue
			}
		}
		inv.Statuses = append(inv.Statuses, status)
	}
	return inv, changed, checks
}

// The final status read may expose a replacement or changed indexed check.
// It can invalidate a workflow, but cannot establish a new result.
func discardSupersededRedChecks(inv reviewprovider.CIResultInventory, workflows map[int64]reviewprovider.ActionsHeadRun, initial, final []reviewprovider.CICheckRun) (reviewprovider.CIResultInventory, bool) {
	type indexedCheck struct{ suite, id int64 }
	original := make(map[indexedCheck]reviewprovider.CICheckRun, len(initial))
	for _, check := range initial {
		original[indexedCheck{check.SuiteID, check.ID}] = check
	}
	exact := map[indexedCheck]reviewprovider.CICheckRun{}
	rerunSuites := map[int64]bool{}
	for _, run := range selectedBranchAttempts(workflows) {
		if run.RunAttempt > 1 && run.Status == "completed" {
			rerunSuites[run.CheckSuiteID] = true
		}
	}
	for _, check := range inv.Checks {
		if rerunSuites[check.SuiteID] {
			exact[indexedCheck{check.SuiteID, check.ID}] = check
		}
	}
	invalidWorkflows := map[branchAttemptKey]bool{}
	type checkIdentity struct {
		workflow branchAttemptKey
		name     string
	}
	unprovenIdentity := map[checkIdentity]bool{}
	key := func(suite int64, run reviewprovider.ActionsHeadRun) branchAttemptKey {
		if run.WorkflowID > 0 {
			return branchAttemptKey{workflow: run.WorkflowID}
		}
		return branchAttemptKey{fallbackSuite: suite}
	}
	selected := selectedBranchAttempts(workflows)
	finalIDs := make(map[indexedCheck]bool, len(final))
	for _, check := range final {
		finalIDs[indexedCheck{check.SuiteID, check.ID}] = true
		run, known := workflows[check.SuiteID]
		if !known || selected[key(check.SuiteID, run)].CheckSuiteID != run.CheckSuiteID {
			continue
		}
		identity := indexedCheck{check.SuiteID, check.ID}
		before, seen := original[identity]
		if qualified, ok := exact[identity]; ok {
			if !sameIndexedBranchResult(qualified, check) &&
				(!seen || !sameIndexedBranchResult(before, check)) {
				invalidWorkflows[key(check.SuiteID, run)] = true
			}
			continue
		}
		// The exact completed rerun owns its jobs. A check with another
		// ID in this suite can be delayed indexing from a prior attempt.
		// A selected-attempt change still invalidates proof independently.
		if rerunSuites[check.SuiteID] {
			continue
		}
		if !seen || !sameIndexedBranchResult(before, check) {
			which := key(check.SuiteID, run)
			invalidWorkflows[which] = true
			if !seen || before.Name != check.Name || before.Status == "completed" || check.Status != "completed" {
				unprovenIdentity[checkIdentity{which, check.Name}] = true
				if seen && before.Name != check.Name {
					unprovenIdentity[checkIdentity{which, before.Name}] = true
				}
			}
		}
	}
	// Only a successful inventory can prove an indexed row disappeared.
	// A completed first-attempt suite without its previously observed
	// checks is incomplete, even when its original checks were green.
	missingFirstAttemptChecks := false
	if final != nil {
		for _, check := range initial {
			run, known := workflows[check.SuiteID]
			which := key(check.SuiteID, run)
			if !known || selected[which].CheckSuiteID != run.CheckSuiteID || run.RunAttempt > 1 {
				continue
			}
			if finalIDs[indexedCheck{check.SuiteID, check.ID}] {
				continue
			}
			if run.RunAttempt == 1 && run.Status == "completed" && run.Conclusion != "skipped" {
				missingFirstAttemptChecks = true
			}
			if check.Status == "completed" && branchFailure(check.Conclusion) {
				invalidWorkflows[which] = true
				unprovenIdentity[checkIdentity{which, check.Name}] = true
			}
		}
	}
	if len(invalidWorkflows) == 0 {
		return inv, missingFirstAttemptChecks
	}
	confirmedRed := map[indexedCheck]bool{}
	for _, check := range final {
		identity := indexedCheck{check.SuiteID, check.ID}
		before, found := original[identity]
		run, bound := workflows[check.SuiteID]
		if found && bound && before.Name == check.Name && run.RunAttempt == 1 &&
			!unprovenIdentity[checkIdentity{key(check.SuiteID, run), check.Name}] &&
			!unprovenIdentity[checkIdentity{key(check.SuiteID, run), ""}] &&
			selected[key(check.SuiteID, run)].CheckSuiteID == run.CheckSuiteID &&
			check.Status == "completed" && branchFailure(check.Conclusion) &&
			sameIndexedBranchResult(before, check) {
			confirmedRed[identity] = true
		}
	}
	retainedRed := map[int64]bool{}
	inv.Checks = slices.DeleteFunc(inv.Checks, func(check reviewprovider.CICheckRun) bool {
		run, bound := workflows[check.SuiteID]
		if !bound {
			return true
		}
		if !invalidWorkflows[key(check.SuiteID, run)] {
			return false
		}
		if confirmedRed[indexedCheck{check.SuiteID, check.ID}] &&
			check.Status == "completed" && branchFailure(check.Conclusion) {
			retainedRed[check.SuiteID] = true
			return false
		}
		return true
	})
	for suite, run := range workflows {
		if invalidWorkflows[key(suite, run)] && !retainedRed[suite] {
			delete(workflows, suite)
		}
	}
	return inv, true
}

func failedBranchStatus(status reviewprovider.CICommitStatus) bool {
	return status.State == "failure" || status.State == "error"
}

func latestBranchStatuses(statuses []reviewprovider.CICommitStatus) map[string]reviewprovider.CICommitStatus {
	selected := make(map[string]reviewprovider.CICommitStatus)
	for _, status := range statuses {
		key := strings.ToLower(status.Context)
		prior, ok := selected[key]
		if !ok || status.UpdatedAt.After(prior.UpdatedAt) || status.UpdatedAt.Equal(prior.UpdatedAt) && status.ID > prior.ID {
			selected[key] = status
		}
	}
	return selected
}

type branchAttemptKey struct{ workflow, fallbackSuite int64 }

func selectedBranchAttempts(runs map[int64]reviewprovider.ActionsHeadRun) map[branchAttemptKey]reviewprovider.ActionsHeadRun {
	selected := map[branchAttemptKey]reviewprovider.ActionsHeadRun{}
	for suite, run := range runs {
		key := branchAttemptKey{workflow: run.WorkflowID}
		if key.workflow <= 0 {
			key.fallbackSuite = suite
		}
		if prior, ok := selected[key]; !ok || newerBranchRun(run, prior) {
			selected[key] = run
		}
	}
	return selected
}

func sameBranchAttempt(a, b reviewprovider.ActionsHeadRun) bool {
	return a.ID == b.ID && a.CheckSuiteID == b.CheckSuiteID && a.WorkflowID == b.WorkflowID &&
		a.RunNumber == b.RunNumber && a.RunAttempt == b.RunAttempt && a.RepositoryID == b.RepositoryID &&
		strings.EqualFold(a.Repository, b.Repository) && a.HeadSHA == b.HeadSHA && a.HeadBranch == b.HeadBranch &&
		a.Event == b.Event && a.Status == b.Status && a.Conclusion == b.Conclusion && a.UpdatedAt.Equal(b.UpdatedAt)
}

type branchAttemptReader interface {
	ObserveActionsRunAttempt(context.Context, string, int64, int64, int64) (reviewprovider.ActionsRunObservation, error)
}

// A rerun can retain its suite ID while the all-checks feed contains old jobs.
// Replace facts only with exact-attempt jobs validated against the same live run.
// An unavailable attempt invalidates just that workflow: retain other exact
// failures but mark the combined result incomplete for recovery.
// Leave time for the final head and repository reads even if exact-attempt
// providers spend their full per-call budgets. Caller cancellation still wins.
const branchValidationReserve = 35 * time.Second

func branchAttemptContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline.Add(-branchValidationReserve))
}

func qualifyBranchReruns(ctx context.Context, reader BranchCIReader, inv reviewprovider.CIResultInventory, workflows map[int64]reviewprovider.ActionsHeadRun) (reviewprovider.CIResultInventory, bool) {
	return qualifyBranchRerunsWithWitnesses(ctx, reader, inv, workflows, nil, nil)
}

func qualifyBranchRerunsWithWitnesses(ctx context.Context, reader BranchCIReader, inv reviewprovider.CIResultInventory, workflows map[int64]reviewprovider.ActionsHeadRun, get func(reviewprovider.ActionsHeadRun) ([]reviewprovider.CICheckRun, bool), keep func(reviewprovider.ActionsHeadRun, []reviewprovider.CICheckRun)) (reviewprovider.CIResultInventory, bool) {
	latest := selectedBranchAttempts(workflows)
	replacements := map[int64][]reviewprovider.CICheckRun{}
	complete := true
	unavailable := func(run reviewprovider.ActionsHeadRun) {
		complete = false
		// Drop stale indexed jobs and do not synthesize a failure from the
		// aggregate conclusion of an attempt we could not qualify.
		replacements[run.CheckSuiteID] = nil
		run.Status, run.Conclusion = "unknown", ""
		workflows[run.CheckSuiteID] = run
	}
	for _, run := range latest {
		if run.RunAttempt <= 1 {
			continue
		}
		if run.Status != "completed" {
			replacements[run.CheckSuiteID] = nil
			continue
		}
		if get != nil {
			if checks, ok := get(run); ok {
				replacements[run.CheckSuiteID] = checks
				continue
			}
		}
		attemptReader, ok := reader.(branchAttemptReader)
		if !ok || ctx.Err() != nil {
			unavailable(run)
			continue
		}
		a, err := attemptReader.ObserveActionsRunAttempt(ctx, run.Repository, run.RepositoryID, run.ID, run.RunAttempt)
		r := a.Run
		if err != nil || r.ID != run.ID || r.CheckSuiteID != run.CheckSuiteID || r.WorkflowID != run.WorkflowID ||
			r.RunNumber != run.RunNumber || r.RunAttempt != run.RunAttempt || r.RepositoryID != run.RepositoryID ||
			!strings.EqualFold(r.Repository, run.Repository) || r.HeadSHA != run.HeadSHA || r.Event != run.Event ||
			r.Status != run.Status || r.Conclusion != run.Conclusion ||
			(!run.UpdatedAt.IsZero() && !r.UpdatedAt.Equal(run.UpdatedAt)) ||
			(len(a.Jobs) == 0 && run.Conclusion != "skipped" && !branchFailure(run.Conclusion)) {
			unavailable(run)
			continue
		}
		checks := make([]reviewprovider.CICheckRun, 0, len(a.Jobs))
		for _, job := range a.Jobs {
			checks = append(checks, reviewprovider.CICheckRun{
				ID: job.CheckRunID, SuiteID: run.CheckSuiteID, Name: job.Name, IdentityName: job.IdentityName, HeadSHA: job.HeadSHA,
				Status: job.Status, Conclusion: job.Conclusion, StartedAt: job.StartedAt, CompletedAt: job.CompletedAt,
			})
		}
		replacements[run.CheckSuiteID] = checks
		// Persist no failure or liveness estimate in the continuation cache.
		// A witness captures immutable completed jobs only, and reuse still
		// requires exact fresh inventory and normal green confirmation.
		if keep != nil && !run.UpdatedAt.IsZero() && (run.Conclusion == "success" || run.Conclusion == "neutral" || run.Conclusion == "skipped") && (len(checks) > 0 || run.Conclusion == "skipped") && !slices.ContainsFunc(checks, func(c reviewprovider.CICheckRun) bool {
			return c.Status != "completed" || c.Conclusion == "stale" || branchFailure(c.Conclusion)
		}) {
			keep(run, checks)
		}
	}
	if len(replacements) == 0 {
		return inv, true
	}
	checks := make([]reviewprovider.CICheckRun, 0, len(inv.Checks))
	for _, c := range inv.Checks {
		if _, ok := replacements[c.SuiteID]; !ok {
			checks = append(checks, c)
		}
	}
	for _, c := range replacements {
		checks = append(checks, c...)
	}
	inv.Checks = checks
	return inv, complete
}

// branchVerdict is one head's CI: red names the failed checks; pending means
// not every check finished; neither with no checks means unknown.
type branchVerdict struct {
	failed  []string
	ids     []string
	facts   []branchFailureFact
	pending bool
	passed  bool
	checks  int
}

func newerBranchRun(a, b reviewprovider.ActionsHeadRun) bool {
	if a.RunNumber != b.RunNumber {
		return a.RunNumber > b.RunNumber
	}
	if a.RunAttempt != b.RunAttempt {
		return a.RunAttempt > b.RunAttempt
	}
	if a.ID != b.ID {
		return a.ID > b.ID
	}
	return a.CheckSuiteID > b.CheckSuiteID
}

func branchFailure(conclusion string) bool {
	return conclusion == "failure" || conclusion == "timed_out" || conclusion == "startup_failure" || conclusion == "action_required"
}

// verdictOf judges the newest run of each check and the newest state of each
// commit status on one head. Cancelled, skipped and neutral are not failures:
// a superseded push cancels its runs.
func verdictOf(inv reviewprovider.CIResultInventory, workflows map[int64]reviewprovider.ActionsHeadRun) branchVerdict {
	type run struct {
		at       time.Time
		label    string
		workflow reviewprovider.ActionsHeadRun
		id       int64
		fail     bool
		passed   bool
		done     bool
	}
	type identity struct {
		name            string
		workflow, suite int64
		status          bool
		aggregate       bool
		checkID         int64
	}
	newest := map[identity]run{}
	keep := func(key identity, r run) {
		old, ok := newest[key]
		newer := !ok
		if ok {
			if key.status {
				newer = r.at.After(old.at) || r.at.Equal(old.at) && r.id > old.id
			} else if newerBranchRun(r.workflow, old.workflow) {
				newer = true
			} else if !newerBranchRun(old.workflow, r.workflow) {
				newer = r.id > old.id
			}
		}
		if newer {
			newest[key] = r
		}
	}
	// Check results and Actions runs are separate reads. A queued current
	// attempt must keep its warning even when the check inventory is older.
	latestWorkflow := map[int64]reviewprovider.ActionsHeadRun{}
	pending := false
	for _, workflow := range workflows {
		if workflow.WorkflowID <= 0 {
			pending = pending || (workflow.Conclusion == "cancelled" || workflow.Conclusion == "stale") || workflow.Status != "" && workflow.Status != "completed"
			continue
		}
		if prior, ok := latestWorkflow[workflow.WorkflowID]; !ok || newerBranchRun(workflow, prior) {
			latestWorkflow[workflow.WorkflowID] = workflow
		}
	}
	for _, workflow := range latestWorkflow {
		pending = pending || (workflow.Conclusion == "cancelled" || workflow.Conclusion == "stale") || workflow.Status != "" && workflow.Status != "completed"
	}
	observedSuites := map[int64]bool{}
	failedSuites := map[int64]bool{}
	for _, c := range inv.Checks {
		workflow := workflows[c.SuiteID]
		if current, ok := latestWorkflow[workflow.WorkflowID]; ok && newerBranchRun(current, workflow) {
			continue
		}
		observedSuites[c.SuiteID] = true
		name := c.IdentityName
		if name == "" {
			name = c.Name
		}
		label, ok := reviewprovider.NormalizeActionsDiagnosticJobLabel(c.Name)
		if !ok {
			label = c.Name
		}
		key := identity{name: name, workflow: workflow.WorkflowID, checkID: c.ID}
		if key.workflow <= 0 {
			key.suite = c.SuiteID
		}
		fail := branchFailure(c.Conclusion)
		done := c.Status == "completed" && c.Conclusion != "stale"
		failedSuites[c.SuiteID] = failedSuites[c.SuiteID] || (done && fail)
		keep(key, run{workflow: workflow, label: label, id: c.ID, fail: fail, passed: c.Conclusion == "success" && workflow.Conclusion != "neutral" && workflow.Conclusion != "skipped", done: done})
	}
	for _, workflow := range latestWorkflow {
		if workflow.Status == "completed" && branchFailure(workflow.Conclusion) && !failedSuites[workflow.CheckSuiteID] {
			// A workflow can fail before it creates any jobs. Keep the
			// workflow-level failure separate from individual job identities.
			keep(identity{name: fmt.Sprintf("workflow %d (%s)", workflow.WorkflowID, workflow.Conclusion), workflow: workflow.WorkflowID, aggregate: true},
				run{workflow: workflow, id: workflow.ID, fail: true, done: true})
		} else if !observedSuites[workflow.CheckSuiteID] && !(workflow.Status == "completed" && workflow.Conclusion == "skipped") {
			pending = true
		}
	}
	statuses := latestBranchStatuses(inv.Statuses)
	for contextKey, s := range statuses {
		keep(identity{name: contextKey, status: true}, run{at: s.UpdatedAt, id: s.ID, fail: s.State == "failure" || s.State == "error", passed: s.State == "success", done: s.State != "pending"})
	}
	displayName := func(key identity) string {
		if key.status {
			return statuses[key.name].Context
		}
		if label := newest[key].label; label != "" {
			return label
		}
		return key.name
	}
	names := map[string]int{}
	identities := map[string]int{}
	stableID := func(key identity) string {
		switch {
		case key.status:
			return "status:" + key.name
		case key.aggregate:
			return fmt.Sprintf("workflow-result:%d", key.workflow)
		case key.workflow > 0:
			return fmt.Sprintf("workflow:%d:%s", key.workflow, key.name)
		default:
			return fmt.Sprintf("suite:%d:%s", key.suite, key.name)
		}
	}
	for key := range newest {
		names[branchContactLabel(displayName(key), "")]++
		identities[stableID(key)]++
	}
	decoratedLabel := func(key identity) string {
		name := displayName(key)
		if names[branchContactLabel(name, "")] == 1 {
			return name
		}
		var suffix string
		switch {
		case key.status:
			suffix = " (commit status)"
		case key.workflow > 0:
			suffix = fmt.Sprintf(" (workflow %d)", key.workflow)
		default:
			suffix = fmt.Sprintf(" (check suite %d)", key.suite)
		}
		return branchContactLabel(name, suffix)
	}
	rendered := map[string]int{}
	for key := range newest {
		rendered[branchContactLabel(decoratedLabel(key), "")]++
	}
	v := branchVerdict{pending: pending}
	for key, r := range newest {
		v.checks++
		if !r.done {
			v.pending = true
			continue
		}
		v.passed = v.passed || r.passed
		if r.fail {
			name := decoratedLabel(key)
			id := stableID(key)
			if key.status && rendered[branchContactLabel(name, "")] > 1 {
				discriminator := sha256.Sum256([]byte(id))
				name = branchContactLabel(name, fmt.Sprintf(" [status %x]", discriminator[:6]))
			}
			if !key.status && !key.aggregate && (rendered[branchContactLabel(name, "")] > 1 || identities[id] > 1) {
				// Labels may collide even when raw identities are distinct.
				suffix := fmt.Sprintf(" [check %d]", key.checkID)
				// Contact delivery keeps the first 48 normalized runes.
				name = branchContactLabel(name, suffix)
			}
			if !key.status && identities[id] > 1 {
				// GitHub exposes check run IDs but no stable logical matrix
				// cell for this ambiguous name. A different observed failing
				// check is a new failure rather than an identical notice.
				id = fmt.Sprintf("ambiguous-check:%d:%s", key.checkID, id)
			}
			v.ids = append(v.ids, id)
			fact := branchFailureFact{ID: id, Label: name, CheckID: key.checkID}
			if key.checkID > 0 {
				fact.RunID, fact.RunAttempt = r.workflow.ID, r.workflow.RunAttempt
			}
			v.facts = append(v.facts, fact)
		}
	}
	disambiguateBranchContactLabels(v.facts)
	for _, fact := range v.facts {
		v.failed = append(v.failed, fact.Label)
	}
	sort.Strings(v.failed)
	sort.Strings(v.ids)
	return v
}

// Only the contact display order changes; the persisted and deduplicated
// sets remain canonical and independent of notice length.
func prioritizeBranchNoticeLabels(prior branchState, exact branchVerdict) []string {
	if len(prior.FailedIDs) == 0 || len(exact.facts) == 0 {
		return exact.failed
	}
	known := make(map[string]bool, len(prior.FailedIDs))
	for _, id := range prior.FailedIDs {
		known[id] = true
	}
	fresh := make(map[string]bool)
	for _, fact := range exact.facts {
		if !known[fact.ID] {
			fresh[fact.Label] = true
		}
	}
	labels := slices.Clone(exact.failed)
	slices.SortStableFunc(labels, func(a, b string) int {
		if fresh[a] == fresh[b] {
			return 0
		}
		if fresh[a] {
			return -1
		}
		return 1
	})
	return labels
}

// Reserve all final normalized labels before resolving collisions, including
// labels added by the check/status decorators. Unique labels are unchanged.
func disambiguateBranchContactLabels(facts []branchFailureFact) {
	reserved := make(map[string]bool, len(facts))
	for _, fact := range facts {
		reserved[branchContactLabel(fact.Label, "")] = true
	}
	if len(reserved) == len(facts) {
		return
	}
	indices := make([]int, len(facts))
	for i := range facts {
		indices[i] = i
	}
	slices.SortFunc(indices, func(a, b int) int {
		if c := strings.Compare(facts[a].ID, facts[b].ID); c != 0 {
			return c
		}
		if c := strings.Compare(facts[a].Label, facts[b].Label); c != 0 {
			return c
		}
		return cmp.Compare(facts[a].CheckID, facts[b].CheckID)
	})
	seen := make(map[string]bool, len(facts))
	next := 0
	for _, i := range indices {
		fact := &facts[i]
		key := branchContactLabel(fact.Label, "")
		if !seen[key] {
			seen[key] = true
			continue
		}
		for {
			next++
			label := branchContactLabel(branchContactLabel(fact.Label, fmt.Sprintf(" [failure %d]", next)), "")
			if !reserved[label] {
				reserved[label] = true
				fact.Label = label
				break
			}
		}
	}
}

func branchContactLabel(name, suffix string) string {
	// Inbox uses the first 48 whitespace-normalized runes.
	label := []rune(strings.Join(strings.Fields(name), " "))
	return string(label[:min(len(label), 48-len([]rune(suffix)))]) + suffix
}

func branchSubject(project, branch string) string { return project + " " + branch }

func branchHealthSubject(subject string) string {
	if len(subject) <= 160 {
		return subject
	}
	return fmt.Sprintf("%s:%x", short(subject, 90), sha256.Sum256([]byte(subject)))
}

// branchStatePrefix keys each watched branch's persisted state in metadata,
// so a restart (every deploy) keeps the last green head and the failure set
// the operators were last told about.
const branchStatePrefix = "instance_health:branch_ci:"

// branchState is one watched branch's last head seen green and the failed
// checks of its current red streak (empty while not red).
type branchState struct {
	RepositoryID int64               `json:"repository_id,omitempty"`
	Green        string              `json:"green,omitempty"`
	Failed       []string            `json:"failed,omitempty"`
	FailedIDs    []string            `json:"failed_ids,omitempty"`
	FailureFacts []branchFailureFact `json:"failure_facts,omitempty"`
	Overflow     bool                `json:"overflow,omitempty"`
}

type branchFailureFact struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	CheckID    int64  `json:"check_id,omitempty"`
	RunID      int64  `json:"run_id,omitempty"`
	RunAttempt int64  `json:"run_attempt,omitempty"`
}

// Cap retained notice state across arbitrarily many partial observations.
// Do not truncate a set: that could falsely report a previous recovery.
const (
	maxBranchFailureFacts      = 4000
	maxBranchFailureStateBytes = 4 << 20
)

func branchStateForRepository(state branchState, repositoryID int64) branchState {
	// Legacy state does not prove which repository supplied its green head.
	if state.RepositoryID != repositoryID {
		return branchState{RepositoryID: repositoryID}
	}
	return state
}

// preserveBranchCheckIDs keeps the stored logical ID for the exact same check
// observation when a same-name peer appears or disappears between polls. Keep
// distinguishing different failing matrix jobs when their name is ambiguous.
func preserveBranchCheckIDs(state branchState, v branchVerdict) branchVerdict {
	known := make(map[int64]string)
	byID := make(map[string]branchFailureFact)
	for _, fact := range state.FailureFacts {
		if fact.CheckID > 0 {
			known[fact.CheckID] = fact.ID
			byID[fact.ID] = fact
		}
	}
	if len(known) == 0 {
		return v
	}
	facts := slices.Clone(v.facts)
	changed := false
	for i, fact := range facts {
		before := known[fact.CheckID]
		prefix := fmt.Sprintf("ambiguous-check:%d:", fact.CheckID)
		if before != "" && strings.TrimPrefix(before, prefix) == strings.TrimPrefix(fact.ID, prefix) {
			if before == fact.ID {
				continue
			}
			facts[i].ID = before
			changed = true
		} else if prior, ok := byID[fact.ID]; ok && fact.CheckID > 0 && fact.CheckID != prior.CheckID &&
			fact.RunID > 0 && fact.RunAttempt > 0 && fact.RunID == prior.RunID && fact.RunAttempt == prior.RunAttempt {
			// The same attempt produced two different check IDs with this
			// logical name. Do not inherit the earlier check's notice.
			facts[i].ID = prefix + fact.ID
			changed = true
		}
	}
	if changed {
		v.facts = facts
		v.ids = make([]string, 0, len(facts))
		for _, fact := range facts {
			v.ids = append(v.ids, fact.ID)
		}
		sort.Strings(v.ids)
	}
	return v
}

// An incomplete read may add exact red facts, but never removes existing
// ones. Legacy rows retain their independently ordered ID and label arrays;
// only a fully qualified verdict replaces that opaque cohort with exact pairs.
func withBranchFailureVerdict(state branchState, v branchVerdict) branchState {
	v = preserveBranchCheckIDs(state, v)
	next := state
	if !v.pending || len(state.Failed) == 0 {
		if !v.pending {
			next.Overflow = false
		}
		next.Failed, next.FailedIDs = v.failed, v.ids
		next.FailureFacts = slices.Clone(v.facts)
	} else {
		if len(v.facts) == 0 {
			return state
		}
		// Known IDs need no new notice. Labels without any matching stored
		// identity remain an opaque legacy cohort until complete evidence.
		knownID := make(map[string]bool, len(state.FailedIDs))
		for _, id := range state.FailedIDs {
			knownID[id] = true
		}
		opaqueLabels := make(map[string]bool)
		if len(state.Failed) != len(state.FailedIDs) {
			knownLabelCount := map[string]int{}
			for _, fact := range state.FailureFacts {
				knownLabelCount[fact.Label]++
			}
			for _, label := range state.Failed {
				if knownLabelCount[label] == 0 {
					opaqueLabels[label] = true
				} else {
					knownLabelCount[label]--
				}
			}
		}
		next.Failed = slices.Clone(state.Failed)
		next.FailedIDs = slices.Clone(state.FailedIDs)
		next.FailureFacts = slices.Clone(state.FailureFacts)
		factIndex := make(map[string]int, len(next.FailureFacts))
		for i, fact := range next.FailureFacts {
			factIndex[fact.ID] = i
		}
		identityUpdated := false
		for _, fact := range v.facts {
			if i, ok := factIndex[fact.ID]; ok && fact.CheckID > 0 && fact.RunID > 0 && fact.RunAttempt > 0 {
				prior := &next.FailureFacts[i]
				if prior.RunID != fact.RunID || prior.RunAttempt < fact.RunAttempt {
					// Refresh exact identity without replacing the retained label
					// or issuing a duplicate notice for the same logical failure.
					prior.CheckID, prior.RunID, prior.RunAttempt = fact.CheckID, fact.RunID, fact.RunAttempt
					identityUpdated = true
				}
			}
			if knownID[fact.ID] || opaqueLabels[fact.Label] {
				continue
			}
			knownID[fact.ID] = true
			next.Failed = append(next.Failed, fact.Label)
			next.FailedIDs = append(next.FailedIDs, fact.ID)
			next.FailureFacts = append(next.FailureFacts, fact)
		}
		if !identityUpdated && len(next.Failed) == len(state.Failed) {
			return state
		}
		sort.Strings(next.Failed)
		sort.Strings(next.FailedIDs)
	}
	if len(next.Failed) > maxBranchFailureFacts {
		state.Overflow = true
		return state
	}
	slices.SortFunc(next.FailureFacts, func(a, b branchFailureFact) int { return strings.Compare(a.ID, b.ID) })
	raw, err := json.Marshal(next)
	if err != nil || len(raw) > maxBranchFailureStateBytes-len(`,"overflow":true`) {
		state.Overflow = true
		return state
	}
	return next
}

func sameBranchFailures(a, b branchState) bool {
	if a.RepositoryID != 0 && a.RepositoryID != b.RepositoryID {
		return false
	}
	// Rows written before stable identity tracking have display labels only.
	if len(a.FailedIDs) == 0 || len(b.FailedIDs) == 0 {
		return slices.Equal(a.Failed, b.Failed)
	}
	return slices.Equal(a.FailedIDs, b.FailedIDs)
}

// branchCI reads every watched branch head and returns the branch_ci_failed
// finding. A branch that cannot be read or is still running keeps its issue
// as it is; only a finished green head or a branch no longer watched clears it.
func (m *Monitor) branchCI(ctx context.Context) (finding, error) {
	f := finding{kind: branchCIKind, keep: map[string]bool{}}
	var watches []core.ProjectBranchWatch
	var unreadable map[string]bool
	states, stored := map[string]branchState{}, map[string]string{}
	redHeads := map[string]string{}
	redFailures := map[string][]string{}
	redTransitions := map[string]string{}
	redFailureSets := map[string]string{}
	if err := func() error {
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		tx, err := m.store.DB().BeginTx(readCtx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer tx.Rollback()
		ctx := readCtx
		if watches, unreadable, err = core.WatchedBranchRoster(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT key,value FROM metadata WHERE key LIKE 'instance\_health:branch\_ci:%' ESCAPE '\'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key, value string
			if err = rows.Scan(&key, &value); err != nil {
				return err
			}
			subject := strings.TrimPrefix(key, branchStatePrefix)
			stored[subject] = value
			var state branchState
			if json.Unmarshal([]byte(value), &state) == nil {
				states[subject] = state
			}
		}
		return rows.Err()
	}(); err != nil {
		return f, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	readers := map[string]BranchCIReader{}
	actionsReadErrors := 0
	for _, target := range m.branchWatchOrder(watches) {
		w, branch := target.watch, target.branch
		subject := branchSubject(w.ProjectID, branch)
		if ctx.Err() != nil {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		reader, found := readers[w.ProjectID]
		if !found {
			reader = m.config.BranchCI(ctx, w.ProjectID)
			readers[w.ProjectID] = reader
		}
		if reader == nil {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		repositoryMatches := func() bool {
			repository, err := reader.BranchRepository(ctx, w.Repository)
			return err == nil && repository.ID == w.RepositoryID && strings.EqualFold(repository.FullName, w.Repository)
		}
		if !repositoryMatches() {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		head, err := reader.BranchHead(ctx, w.Repository, branch)
		if err != nil || len(head) != 40 {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		inv, statusOnly, err := branchCIWithStatusFallback(ctx, reader, w.Repository, head)
		if err != nil || inv.HeadSHA != head || !strings.EqualFold(inv.Repository, w.Repository) {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		// Qualify both red and green results using only this branch’s push runs.
		var workflows, observedWorkflows map[int64]reviewprovider.ActionsHeadRun
		var initiallyIndexed []reviewprovider.CICheckRun
		var v branchVerdict
		var runs reviewprovider.ActionsHeadInventory
		if !statusOnly {
			runs, err = reader.ActionsRunsForHead(ctx, w.Repository, w.RepositoryID, head)
		}
		if statusOnly {
			v = verdictOf(inv, nil)
			v.pending = true
		} else if err != nil {
			if ctx.Err() != nil {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			actionsReadErrors++
			var providerErr *reviewprovider.Error
			if !errors.As(err, &providerErr) || (providerErr.Code != "provider_unavailable" &&
				providerErr.Code != "provider_rate_limited" && providerErr.Code != "provider_inventory_incomplete") {
				// Retain the strict refusal for unverifiable identity and
				// other unexpected provider errors.
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			// Commit statuses are independent of Actions attribution. Do
			// not use any check result or authorize green from this poll.
			inv.Checks = nil
			v = verdictOf(inv, nil)
			v.pending = true
		} else {
			if runs.RepositoryID != w.RepositoryID || !strings.EqualFold(runs.Repository, w.Repository) || runs.HeadSHA != head {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			var bound bool
			inv, workflows, bound = ownChecks(inv, runs, branch)
			if !bound {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			attemptCtx, cancelAttempts := branchAttemptContext(ctx)
			observedWorkflows = maps.Clone(workflows)
			initiallyIndexed = slices.Clone(inv.Checks)
			get, keep := m.branchAttemptWitnesses(reader, subject, w.Repository)
			var complete bool
			inv, complete = qualifyBranchRerunsWithWitnesses(attemptCtx, reader, inv, workflows, get, keep)
			cancelAttempts()
			v = verdictOf(inv, workflows)
			v.pending = v.pending || !complete || hasUnattributedBranchPush(runs)
		}
		if latest, err := reader.BranchHead(ctx, w.Repository, branch); err != nil || latest != head || !repositoryMatches() {
			f.keep[branchHealthSubject(subject)] = true
			continue
		}
		if len(v.failed) > 0 {
			confirmed := inv
			var statusesChanged bool
			var earlyChecks []reviewprovider.CICheckRun
			if len(observedWorkflows) > 0 {
				// An early source disagreement protects retained history, but
				// the final read gets all original status candidates.
				_, statusesChanged, earlyChecks = confirmRedBranchStatuses(ctx, reader, w.Repository, head, inv, false)
			}
			if ctx.Err() != nil {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			if latest, err := reader.BranchHead(ctx, w.Repository, branch); err != nil || latest != head {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			// A same-head rerun may have queued during status or head confirmation.
			// Reconfirm only the already observed Actions evidence and retain
			// independently confirmed external statuses.
			confirmed, confirmedWorkflows, attemptsChanged := confirmRedBranchAttempts(ctx, reader, w.Repository, w.RepositoryID, head, branch, observedWorkflows, confirmed, workflows)
			if ctx.Err() != nil || !repositoryMatches() {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			// A status-only verdict needs just this late confirmation. With
			// Actions, confirm again because the external result could have
			// changed while reading the exact attempts.
			confirmed, finalStatusesChanged, finalChecks := confirmRedBranchStatuses(ctx, reader, w.Repository, head, confirmed, true)
			// The fallback can confirm statuses, but cannot prune an
			// earlier retained failure without a complete check inventory.
			incompleteFinalChecks := finalChecks == nil
			// A failed final read cannot restore an earlier contradicted check.
			if incompleteFinalChecks {
				finalChecks = earlyChecks
			}
			confirmed, checksChanged := discardSupersededRedChecks(confirmed, confirmedWorkflows, initiallyIndexed, finalChecks)
			// The final CI inventory can race a same-head rerun whose checks aren't
			// indexed yet. Recheck Actions afterward; it only discards evidence.
			confirmed, confirmedWorkflows, finalAttemptsChanged := confirmRedBranchAttempts(ctx, reader, w.Repository, w.RepositoryID, head, branch, observedWorkflows, confirmed, confirmedWorkflows)
			// A previously confirmed external failure may recover during
			// that last Actions read. If this late status check supplies a
			// successful check inventory, it can also contradict existing
			// workflow evidence, but cannot add a result or restore proof.
			lateStatusRead := slices.ContainsFunc(confirmed.Statuses, failedBranchStatus)
			confirmed, lateStatusesChanged, lateChecks := confirmRedBranchStatuses(ctx, reader, w.Repository, head, confirmed, false)
			var lateChecksChanged bool
			if lateChecks != nil {
				confirmed, lateChecksChanged = discardSupersededRedChecks(confirmed, confirmedWorkflows, initiallyIndexed, lateChecks)
			}
			// If the optional late inventory was read, its result can race
			// another attempt movement. Reconfirm only surviving Actions proof.
			var afterLateAttemptsChanged, afterActionsStatusesChanged, afterActionsChecksChanged bool
			if observedWorkflows != nil && lateStatusRead {
				confirmed, confirmedWorkflows, afterLateAttemptsChanged = confirmRedBranchAttempts(ctx, reader, w.Repository, w.RepositoryID, head, branch, observedWorkflows, confirmed, confirmedWorkflows)
				// Confirm only surviving external failures after the final Actions
				// read. It cannot restore a discarded check or introduce a failure.
				var afterActionsChecks []reviewprovider.CICheckRun
				confirmed, afterActionsStatusesChanged, afterActionsChecks = confirmRedBranchStatuses(ctx, reader, w.Repository, head, confirmed, false)
				if afterActionsChecks != nil {
					confirmed, afterActionsChecksChanged = discardSupersededRedChecks(confirmed, confirmedWorkflows, initiallyIndexed, afterActionsChecks)
				}
			}
			if attemptsChanged || finalAttemptsChanged || afterLateAttemptsChanged || afterActionsStatusesChanged || afterActionsChecksChanged || statusesChanged || finalStatusesChanged || lateStatusesChanged || checksChanged || lateChecksChanged || incompleteFinalChecks || (lateStatusRead && lateChecks == nil) {
				v = verdictOf(confirmed, confirmedWorkflows)
				v.pending = true
			}
		} else if len(v.failed) == 0 && !v.pending && v.passed {
			if !confirmGreenBranchStatuses(ctx, reader, w.Repository, head, inv.Statuses, initiallyIndexed, inv.Checks, workflows) ||
				!confirmGreenBranchAttempts(ctx, reader, w.Repository, w.RepositoryID, head, branch, workflows) {
				v.pending = true
			} else if latest, err := reader.BranchHead(ctx, w.Repository, branch); err != nil || latest != head {
				v.pending = true
			} else if !confirmGreenBranchAttempts(ctx, reader, w.Repository, w.RepositoryID, head, branch, workflows) ||
				!confirmGreenBranchStatuses(ctx, reader, w.Repository, head, inv.Statuses, initiallyIndexed, inv.Checks, workflows) ||
				!confirmGreenBranchAttempts(ctx, reader, w.Repository, w.RepositoryID, head, branch, workflows) ||
				!confirmGreenBranchStatuses(ctx, reader, w.Repository, head, inv.Statuses, initiallyIndexed, inv.Checks, workflows) ||
				!confirmGreenBranchAttempts(ctx, reader, w.Repository, w.RepositoryID, head, branch, workflows) ||
				!confirmGreenBranchStatuses(ctx, reader, w.Repository, head, inv.Statuses, initiallyIndexed, inv.Checks, workflows) ||
				!repositoryMatches() {
				// New status contexts and even a repository replacement may be
				// hidden by an unchanged Actions inventory (including an empty one).
				v.pending = true
			}
		}
		// A newly queued same-head rerun need not have an indexed check. Look
		// for it after the final result read and before declaring
		// recovery. These are bounded observations, not an atomic provider snapshot.
		if len(v.failed) == 0 && !v.pending && v.passed &&
			!confirmGreenBranchAttempts(ctx, reader, w.Repository, w.RepositoryID, head, branch, workflows) {
			v.pending = true
		}
		// Confirm the exact head after the last provider confirmation, before
		// either applying a failure or clearing its existing issue.
		if len(v.failed) > 0 || (!v.pending && v.passed) {
			if ctx.Err() != nil {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
			if latest, err := reader.BranchHead(ctx, w.Repository, branch); err != nil || latest != head || !repositoryMatches() {
				f.keep[branchHealthSubject(subject)] = true
				continue
			}
		}
		state := branchStateForRepository(states[subject], w.RepositoryID)
		switch {
		case len(v.failed) > 0:
			// A new failure set while already red is a new break: tell
			// the operators again (7e26126 then a474836, 12 Dec 2026).
			exact := preserveBranchCheckIDs(state, v)
			redFailures[subject] = prioritizeBranchNoticeLabels(state, exact)
			state = withBranchFailureVerdict(state, v)
			redHeads[subject] = head
			exact = preserveBranchCheckIDs(state, v)
			exactState := branchState{RepositoryID: w.RepositoryID, FailedIDs: exact.ids, Failed: exact.failed}
			redTransitions[subject] = branchFailureTransition(exactState, head)
			redFailureSets[subject] = branchFailureTransition(exactState, "")
			f.problems = append(f.problems, observation{kind: branchCIKind, subject: branchHealthSubject(subject), severity: "warning", escalate: branchCIEscalate, detail: branchDetail(w, branch, head, state.Green, v.failed)})
		case v.pending || !v.passed:
			f.keep[branchHealthSubject(subject)] = true
		default:
			state = branchState{RepositoryID: w.RepositoryID, Green: head}
		}
		states[subject] = state
	}
	if actionsReadErrors > 0 {
		slog.WarnContext(ctx, "Watched branch Actions inventory could not be read", "branches", actionsReadErrors)
	}
	f.branches = &branchFindings{watches: watches, states: states, stored: stored, redHeads: redHeads, redFailures: redFailures, redTransitions: redTransitions, redFailureSets: redFailureSets, readers: readers, unreadable: unreadable}
	f.ok = true
	return f, nil
}

type branchWatchTarget struct {
	watch  core.ProjectBranchWatch
	branch string
}

func (m *Monitor) branchWatchOrder(watches []core.ProjectBranchWatch) []branchWatchTarget {
	var targets []branchWatchTarget
	for _, watch := range watches {
		for _, branch := range watch.Branches {
			targets = append(targets, branchWatchTarget{watch, branch})
		}
	}
	if len(targets) > 0 {
		m.mu.Lock()
		start := int(m.branchNext % uint64(len(targets)))
		m.branchNext++
		m.mu.Unlock()
		return append(append(make([]branchWatchTarget, 0, len(targets)), targets[start:]...), targets[:start]...)
	}
	return targets
}

type branchFindings struct {
	watches          []core.ProjectBranchWatch
	states           map[string]branchState
	stored, redHeads map[string]string
	redFailures      map[string][]string
	redTransitions   map[string]string
	redFailureSets   map[string]string
	readers          map[string]BranchCIReader
	unreadable       map[string]bool
}

// discardStaleBranchObservations preserves previously known issues and metadata
// for projects whose watch authority changed during collection.
func discardStaleBranchObservations(f *finding, observed, current []core.ProjectBranchWatch, stored, upsert map[string]string, staleCapability map[string]bool) {
	stale := make(map[string]bool)
	before := make(map[string]core.ProjectBranchWatch, len(observed))
	for _, watch := range observed {
		before[watch.ProjectID] = watch
		stale[watch.ProjectID] = true
	}
	for _, watch := range current {
		old, found := before[watch.ProjectID]
		stale[watch.ProjectID] = staleCapability[watch.ProjectID] || !found || old.RepositoryID != watch.RepositoryID || old.Repository != watch.Repository ||
			old.Revision != watch.Revision || !slices.Equal(old.Branches, watch.Branches)
	}

	suppress := make(map[string]bool)
	hold := func(subject string) {
		h := branchHealthSubject(subject)
		f.keep[h] = true
		suppress[h] = true
		delete(upsert, subject)
	}
	for _, list := range [][]core.ProjectBranchWatch{observed, current} {
		for _, watch := range list {
			if stale[watch.ProjectID] {
				for _, branch := range watch.Branches {
					hold(branchSubject(watch.ProjectID, branch))
				}
			}
		}
	}
	for subject := range stored {
		project, _, _ := strings.Cut(subject, " ")
		if stale[project] {
			hold(subject)
		}
	}
	f.problems = slices.DeleteFunc(f.problems, func(p observation) bool { return suppress[p.subject] })
}

// reconcileBranchStates commits the failure-set transition, the contact
// notice and the operator alert under the same health reconciliation.
func reconcileBranchStates(ctx context.Context, tx *sql.Tx, f *finding, isolated *[]error, now time.Time) error {
	observed := f.branches
	watches, states, stored, redHeads := observed.watches, observed.states, observed.stored, observed.redHeads
	watched := map[string]bool{}
	for _, w := range watches {
		for _, branch := range w.Branches {
			watched[branchSubject(w.ProjectID, branch)] = true
		}
	}
	upsert, drop := map[string]string{}, []string{}
	for subject, state := range states {
		if !watched[subject] {
			continue
		}
		raw, err := json.Marshal(state)
		if err != nil {
			return err
		}
		if !f.keep[branchHealthSubject(subject)] {
			upsert[subject] = string(raw)
		}
	}
	currentWatches, unreadable, err := core.WatchedBranchRoster(ctx, tx)
	if err != nil {
		return err
	}
	maps.Copy(unreadable, observed.unreadable)
	observed.unreadable = unreadable
	if len(unreadable) != 0 {
		*isolated = append(*isolated, core.UnreadableWatchedBranchesError())
	}
	// The current watch set is authoritative even when a contact failure
	// rolled back the branch-state row or collection used an older watch.
	if err := resolveUnwatchedBranchIssues(ctx, tx, currentWatches, unreadable, now); err != nil {
		return err
	}
	// A changed watch selection invalidates only that project's observed
	// state and alerts. Keep those issues while other projects reconcile.
	stale := maps.Clone(unreadable)
	for project, reader := range observed.readers {
		if binding, ok := reader.(branchBindingReader); ok {
			matches, err := binding.BranchBindingCurrent(ctx, tx, project)
			stale[project] = stale[project] || err != nil || !matches
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				*isolated = append(*isolated, fmt.Errorf("branch CI binding %s: %w", project, err))
			}
		}
	}
	discardStaleBranchObservations(f, watches, currentWatches, stored, upsert, stale)
	current := map[string]bool{}
	for _, watch := range currentWatches {
		for _, branch := range watch.Branches {
			current[branchSubject(watch.ProjectID, branch)] = true
		}
	}
	for subject := range stored {
		project, _, _ := strings.Cut(subject, " ")
		if !current[subject] && !unreadable[project] {
			drop = append(drop, subject)
		}
	}
	if len(upsert) == 0 && len(drop) == 0 {
		return nil
	}
	redProblems := make(map[string]observation, len(f.problems))
	for _, problem := range f.problems {
		redProblems[problem.subject] = problem
	}
	handled := make(map[string]bool, len(redProblems))
	for _, subject := range slices.Sorted(maps.Keys(upsert)) {
		if !current[subject] {
			continue
		}
		if _, err := tx.ExecContext(ctx, "SAVEPOINT branch_contact_subject"); err != nil {
			return err
		}
		openings := make(map[string]branchOpening, 1)
		err := persistBranchSubject(ctx, tx, subject, upsert, observed, openings)
		if errors.Is(err, errStaleBranchState) {
			healthSubject := branchHealthSubject(subject)
			f.keep[healthSubject] = true
			f.problems = slices.DeleteFunc(f.problems, func(p observation) bool { return p.subject == healthSubject })
		} else if err != nil {
			var contactErr branchContactError
			if !errors.As(err, &contactErr) || ctx.Err() != nil {
				return err
			}
			if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO branch_contact_subject"); rollbackErr != nil {
				return errors.Join(err, rollbackErr)
			}
			*isolated = append(*isolated, fmt.Errorf("branch CI contact %s: %w", subject, errors.Join(ErrBranchContactDelivery, contactErr.error)))
			// Keep the observed health issue. The rolled-back contact cursor
			// and state allow another handoff attempt if CI is still red.
		}
		if !errors.Is(err, errStaleBranchState) {
			health := branchHealthSubject(subject)
			state := states[subject]
			if redHeads[subject] != "" {
				project, _, _ := strings.Cut(subject, " ")
				if problem, ok := redProblems[health]; ok {
					problem.subject = short(problem.subject, 160)
					if err := observe(ctx, tx, now, problem, nil); err != nil {
						return err
					}
					handled[health] = true
					f.keep[problem.subject] = true
				}
				transition := branchOperatorOpening{Project: project, Transition: observed.redTransitions[subject], FailureSet: observed.redFailureSets[subject], contactSubject: subject}
				var prior branchState
				_ = json.Unmarshal([]byte(stored[subject]), &prior)
				newOccurrence := shouldNotifyBranchFailure(prior, state)
				openingErr := persistBranchOperatorOpening(ctx, tx, health, transition, newOccurrence)
				if openingErr == nil {
					openingErr = recordBranchOpenings(ctx, tx, openings)
				}
				if openingErr != nil {
					var sqlite interface{ Code() int }
					if ctx.Err() != nil || !errors.As(openingErr, &sqlite) || sqlite.Code()&0xff != 19 {
						return openingErr
					}
					if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO branch_contact_subject"); rollbackErr != nil {
						return errors.Join(openingErr, rollbackErr)
					}
					// The observation was also rolled back. The ordinary pass
					// can retain the issue, but a different old occurrence must
					// not authorize a same-project opening for the new facts.
					if newOccurrence {
						if err := retireSupersededBranchOpening(ctx, tx, health, transition); err != nil {
							return err
						}
					}
					delete(handled, health)
					*isolated = append(*isolated, fmt.Errorf("branch CI opening %s: %w", subject, errors.Join(ErrBranchContactDelivery, openingErr)))
				}
			} else if err == nil && state.Green != "" && !f.keep[health] {
				if err := resolveConfirmedGreenBranch(ctx, tx, health, now); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, "RELEASE branch_contact_subject"); err != nil {
			return err
		}
	}
	f.problems = slices.DeleteFunc(f.problems, func(p observation) bool { return handled[p.subject] })
	for _, subject := range drop {
		if current[subject] {
			continue
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=? AND value=?`, branchStatePrefix+subject, stored[subject])
		if err != nil {
			return err
		}
		removed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		health := branchHealthSubject(subject)
		if removed == 0 {
			f.keep[health] = true
			continue
		}
		// Resolve this exact episode before removing its duplicate guards,
		// even when the generic recovery page is elsewhere in the watch set.
		if err := resolveConfirmedGreenBranch(ctx, tx, health, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM metadata WHERE key IN (?,?)", branchOpeningKey(health), branchOperatorOpeningKey(health)); err != nil {
			return err
		}
	}
	return nil
}

var errStaleBranchState = errors.New("branch CI state no longer matches collection")

type branchContactError struct{ error }

func shouldNotifyBranchFailure(before, after branchState) bool {
	prior := branchStateForRepository(before, after.RepositoryID)
	return !sameBranchFailures(before, after) || after.Overflow && !prior.Overflow
}

func persistBranchSubject(ctx context.Context, tx *sql.Tx, subject string, upsert map[string]string, observed *branchFindings, openings map[string]branchOpening) error {
	stored, redHeads, states := observed.stored, observed.redHeads, observed.states
	project, branch, _ := strings.Cut(subject, " ")
	value := upsert[subject]
	result, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value)
 SELECT ?,? WHERE ?='' OR EXISTS(SELECT 1 FROM metadata WHERE key=?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE metadata.value=?`,
		branchStatePrefix+subject, value, stored[subject], branchStatePrefix+subject, stored[subject])
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return errStaleBranchState
	}
	var before branchState
	_ = json.Unmarshal([]byte(stored[subject]), &before)
	failed := observed.redFailures[subject]
	// Overflow retains the previous set but deserves one bounded contact notice
	// while the incomplete evidence prevents recording the newly verified facts.
	prior := branchStateForRepository(before, states[subject].RepositoryID)
	overflow := states[subject].Overflow && !prior.Overflow
	if !shouldNotifyBranchFailure(before, states[subject]) {
		return nil
	}
	if len(failed) == 0 {
		return nil
	}
	worker, err := inbox.ContactFeedRecipient(ctx, tx, project)
	if err != nil {
		return branchContactError{err}
	}
	if worker == "" {
		// A committed intervening failure set retires the old occurrence
		// even if there is no eligible recipient for this transition.
		_, err := advanceBranchContactCursor(ctx, tx, subject)
		if err != nil {
			return branchContactError{err}
		}
		return nil
	}
	health := branchHealthSubject(subject)
	issue, err := openBranchEpisode(ctx, tx, health)
	if err != nil {
		return branchContactError{err}
	}
	receipt, err := readBranchOperatorOpening(ctx, tx, health)
	if err != nil {
		return branchContactError{err}
	}
	contactKey := "instance_health:branch_contact_exact:" + subject
	transition, failureSet := observed.redTransitions[subject], observed.redFailureSets[subject]
	recordExactCoverage := func(revision string) error {
		if transition == "" {
			return nil
		}
		identity := transition
		if failureSet != "" {
			identity = "set:" + failureSet
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value`, contactKey, revision+" "+worker+" "+identity)
		return err
	}
	// An operator opening covers the matching exact observation and
	// contact occurrence, never a later red-to-red revisit of its set.
	if !overflow && issue.ID != "" && receipt.Issue == issue.ID && receipt.Project == project &&
		(receipt.Transition == observed.redTransitions[subject] ||
			(receipt.FailureSet != "" && receipt.FailureSet == observed.redFailureSets[subject])) && slices.Contains(receipt.Delivered, worker) {
		if receipt.ContactCursor != "" {
			cursor, err := branchContactCursor(ctx, tx, subject)
			if err != nil {
				return branchContactError{err}
			}
			if cursor == receipt.ContactCursor {
				// This exact changed occurrence was already delivered by the
				// operator path. Retire the previous contact receipt without
				// sending the same worker another message.
				revision, err := advanceBranchContactCursor(ctx, tx, subject)
				if err != nil {
					return branchContactError{err}
				}
				if err := recordExactCoverage(revision); err != nil {
					return branchContactError{err}
				}
				return nil
			}
		} else if len(prior.Failed) == 0 && !prior.Overflow {
			// Old receipts can still acknowledge the original opening retry.
			return nil
		}
	}
	// An incomplete read can already deliver the exact observed red set while
	// retaining an older failure in state. Pruning that older failure must not
	// repeat the notice. Bind the delivered observation to the current
	// occurrence and recipient so a real intervening transition may re-open it.
	if !overflow && transition != "" && (len(prior.Failed) != 0 || prior.Overflow) {
		cursor, err := branchContactCursor(ctx, tx, subject)
		if err != nil {
			return branchContactError{err}
		}
		var exact bool
		// Legacy receipts bind the original head; current receipts bind the
		// same repository and failure set independently of head movement.
		prefix := cursor + " " + worker + " "
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metadata WHERE key=? AND (value=? OR (?<>'' AND value=?)))`,
			contactKey, prefix+transition, failureSet, prefix+"set:"+failureSet).Scan(&exact); err != nil {
			return branchContactError{err}
		}
		if cursor != "" && cursor != "0" && exact {
			return nil
		}
	}
	scope := core.Scope{ProjectID: project, PrincipalID: servicePrincipal}
	revision, err := advanceBranchContactCursor(ctx, tx, subject)
	if err != nil {
		return branchContactError{err}
	}
	id, err := inbox.PublishContactRed(ctx, tx, scope, worker, branch, redHeads[subject], "revision:"+revision, failed, overflow)
	if err != nil {
		return branchContactError{err}
	}
	if id == "" {
		// The inbox did not confirm an active recipient or a delivery.
		// Roll back the branch transition and cursor so it can retry.
		return branchContactError{errors.New("branch contact publication did not confirm delivery")}
	}
	if err := recordExactCoverage(revision); err != nil {
		return branchContactError{err}
	}
	if issue.NotifiedAt == "" {
		openings[health] = branchOpening{project, worker}
	}
	return nil
}

// Keep this cursor across recovery and unwatching. Advancement and any
// notice share the enclosing branch transition's rollback and commit.
func advanceBranchContactCursor(ctx context.Context, tx *sql.Tx, subject string) (string, error) {
	var revision string
	err := tx.QueryRowContext(ctx, `INSERT INTO metadata(key,value) VALUES(?, '1')
 ON CONFLICT(key) DO UPDATE SET value=CAST(value AS INTEGER)+1
 WHERE CAST(value AS INTEGER)<9223372036854775807 RETURNING value`,
		branchContactCursorKey(subject)).Scan(&revision)
	return revision, err
}

// branchDetail is the one message for every project's red branch: the red
// head, its failed checks, and the last green head with the compare link of
// the break, or plainly that no green head has been seen yet.
func branchDetail(w core.ProjectBranchWatch, branch, head, green string, failed []string) string {
	names := failed
	if len(names) > 3 {
		names = append(append([]string{}, names[:3]...), fmt.Sprintf("%d more", len(failed)-3))
	}
	prefix := fmt.Sprintf("%s branch %s is red at %s:", w.ProjectName, branch, head[:12])
	checks := strings.Join(names, ", ")
	const advice = " Every PR based on this branch inherits the break; fix the branch first."
	if len(green) == 40 && green != head {
		comparison := fmt.Sprintf(" Last green %s; the break is in https://github.com/%s/compare/%s...%s .", green[:12], w.Repository, green[:12], head[:12])
		// Keep the whole compare URL in the stored issue detail. Reserve
		// the comparison before allocating space to display text or advice.
		budget := 400 - len(comparison) - len("  failed.")
		location := fmt.Sprintf(" is red at %s:", head[:12])
		if len(prefix)+len(checks) > budget {
			prefix = short(fmt.Sprintf("%s branch %s", w.ProjectName, branch), max(0, (budget-len(location))/2)) + location
		}
		checks = short(checks, max(0, budget-len(prefix)))
		return prefix + " " + checks + " failed." + comparison + advice
	}
	suffix := " failed."
	if green == "" {
		suffix += " FireController has not seen this branch green yet, so it cannot name the commit range of the break."
	}
	suffix += advice
	budget := 400 - len(suffix) - 1 // Includes the separating space after the prefix.
	location := fmt.Sprintf(" is red at %s:", head[:12])
	if len(prefix)+len(checks) > budget {
		prefix = short(fmt.Sprintf("%s branch %s", w.ProjectName, branch), (budget-len(location))/2) + location
	}
	checks = short(checks, budget-len(prefix))
	return prefix + " " + checks + suffix
}
