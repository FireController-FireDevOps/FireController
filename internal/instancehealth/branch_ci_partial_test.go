package instancehealth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestWatchedBranchUnattributedPushPreventsRecovery(t *testing.T) {
	runs := reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{
		{CheckSuiteID: 10, WorkflowID: 100, HeadBranch: "develop", Event: "push", Status: "completed"},
		{CheckSuiteID: 20, WorkflowID: 200, Event: "push", Status: "completed", Conclusion: "failure"},
		{CheckSuiteID: 30, WorkflowID: 300, Event: "pull_request", Status: "completed", Conclusion: "failure"},
	}}
	checks := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
		{ID: 10, SuiteID: 10, Name: "passing check", Status: "completed", Conclusion: "success"},
		{ID: 20, SuiteID: 20, Name: "unknown branch failure", Status: "completed", Conclusion: "failure"},
	}}
	own, workflows, ok := ownChecks(checks, runs, "develop")
	v := verdictOf(own, workflows)
	if !ok || !v.passed || len(v.failed) != 0 || !hasUnattributedBranchPush(runs) {
		t.Fatalf("unattributed push must hold recovery without supplying a red verdict: %+v", v)
	}
	runs.Runs[1].HeadBranch = "another"
	if hasUnattributedBranchPush(runs) {
		t.Fatal("unattributed PR and explicit other push must not hold recovery")
	}
}

type unavailableBranchAttemptFixture struct{ BranchCIReader }

func (unavailableBranchAttemptFixture) ObserveActionsRunAttempt(context.Context, string, int64, int64, int64) (reviewprovider.ActionsRunObservation, error) {
	return reviewprovider.ActionsRunObservation{}, errors.New("synthetic attempt read unavailable")
}

func TestWatchedBranchKeepsExactRedWhenCompanionAttemptUnavailable(t *testing.T) {
	inv := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: "obsolete job", Status: "completed", Conclusion: "failure"},
		{ID: 2, SuiteID: 20, Name: "verified failed check", Status: "completed", Conclusion: "failure"},
	}}
	workflows := map[int64]reviewprovider.ActionsHeadRun{
		10: {CheckSuiteID: 10, WorkflowID: 100, ID: 1, RunAttempt: 2, Status: "completed", Conclusion: "failure"},
		20: {CheckSuiteID: 20, WorkflowID: 200, ID: 2, RunAttempt: 1, Status: "completed", Conclusion: "failure"},
	}
	qualified, complete := qualifyBranchReruns(t.Context(), unavailableBranchAttemptFixture{}, inv, workflows)
	v := verdictOf(qualified, workflows)
	if complete || !v.pending || !slices.Equal(v.failed, []string{"verified failed check"}) {
		t.Fatalf("expected only the companion workflow's exact failure: complete=%t, verdict=%+v", complete, v)
	}
}

func TestWatchedBranchWithIncompleteRerunKeepsPreviouslyNotifiedSet(t *testing.T) {
	before := branchState{RepositoryID: 1, Failed: []string{"A", "B"}, FailedIDs: []string{"workflow:1:A", "workflow:2:B"}}
	v := branchVerdict{pending: true, failed: []string{"B"}, ids: []string{"workflow:2:B"}}
	if got := withBranchFailureVerdict(before, v); !slices.Equal(before.Failed, got.Failed) || !slices.Equal(before.FailedIDs, got.FailedIDs) {
		t.Fatalf("incomplete A rerun was mistaken for recovery: %+v", got)
	}
	if got := withBranchFailureVerdict(branchState{RepositoryID: 1}, v); !slices.Equal(got.Failed, v.failed) {
		t.Fatalf("a fresh verified failure was suppressed: %+v", got)
	}
	v.pending = false
	if got := withBranchFailureVerdict(before, v); !slices.Equal(got.FailedIDs, v.ids) {
		t.Fatalf("qualified A rerun did not retire the previous failure: %+v", got)
	}
}

func TestPartialBranchFailureFactsAppendWithoutPairingLegacyRows(t *testing.T) {
	before := branchState{RepositoryID: 1, Failed: []string{"Alpha", "Zulu"}, FailedIDs: []string{"workflow:1:Zulu", "workflow:2:Alpha"}}
	v := branchVerdict{pending: true, facts: []branchFailureFact{
		{ID: "workflow:2:Alpha", Label: "Alpha"},
		{ID: "workflow:3:New", Label: "New"},
	}}
	after := withBranchFailureVerdict(before, v)
	if !slices.Equal(after.Failed, []string{"Alpha", "New", "Zulu"}) ||
		!slices.Equal(after.FailedIDs, []string{"workflow:1:Zulu", "workflow:2:Alpha", "workflow:3:New"}) ||
		!slices.Equal(after.FailureFacts, v.facts[1:]) || sameBranchFailures(before, after) {
		t.Fatalf("did not add exact B while preserving unpaired legacy A: %+v", after)
	}
	if repeated := withBranchFailureVerdict(after, v); !sameBranchFailures(after, repeated) {
		t.Fatalf("same partial observation was not quiet: %+v", repeated)
	}
	legacyLabels := branchState{Failed: []string{"Alpha"}}
	if got := withBranchFailureVerdict(legacyLabels, v); !slices.Equal(got.Failed, []string{"Alpha", "New"}) || !slices.Equal(got.FailureFacts, v.facts[1:]) {
		t.Fatalf("label-only legacy identity was guessed: %+v", got)
	}
}

func TestPartialBranchFailureFactsBoundRetainedState(t *testing.T) {
	before := branchState{Failed: make([]string, maxBranchFailureFacts), FailedIDs: make([]string, maxBranchFailureFacts)}
	for i := range before.Failed {
		before.Failed[i] = fmt.Sprintf("job-%04d", i)
		before.FailedIDs[i] = fmt.Sprintf("workflow:%04d:check", i)
	}
	wantLabels, wantIDs := slices.Clone(before.Failed), slices.Clone(before.FailedIDs)
	v := branchVerdict{pending: true, facts: []branchFailureFact{{ID: "new", Label: "new"}}}
	if got := withBranchFailureVerdict(before, v); !got.Overflow || len(got.FailureFacts) != 0 || !slices.Equal(got.Failed, wantLabels) || !slices.Equal(got.FailedIDs, wantIDs) {
		t.Fatal("capped partial update changed the retained labels or IDs, added facts, or failed to mark overflow")
	}
}

func TestWatchedBranchDetailKeepsCompleteCompareURL(t *testing.T) {
	watch := core.ProjectBranchWatch{Repository: "example/home", ProjectName: strings.Repeat("long name ", 100)}
	branch := strings.Repeat("long-branch-", 100)
	detail := short(branchDetail(watch, branch, strings.Repeat("a", 40), strings.Repeat("b", 40), []string{strings.Repeat("long check ", 100)}), 400)
	if !strings.Contains(detail, "Last green bbbbbbbbbbbb") ||
		!strings.Contains(detail, "https://github.com/example/home/compare/bbbbbbbbbbbb...aaaaaaaaaaaa .") {
		t.Fatal("stored detail dropped the comparison", detail)
	}
}

func TestWatchedBranchDetailKeepsMissingBaselineExplanation(t *testing.T) {
	watch := core.ProjectBranchWatch{Repository: "example/home", ProjectName: strings.Repeat("今", 30)}
	detail := branchDetail(watch, strings.Repeat("え", 60), strings.Repeat("a", 40), "", []string{strings.Repeat("水", 73)})
	if len(detail) > 400 || !utf8.ValidString(detail) ||
		!strings.Contains(detail, "has not seen this branch green yet, so it cannot name the commit range of the break.") {
		t.Fatalf("bounded detail lost its explanation: bytes=%d detail=%q", len(detail), detail)
	}
}

func TestWatchedBranchAttemptDeadlinePreservesFinalValidationTime(t *testing.T) {
	parent, cancel := context.WithTimeout(t.Context(), branchValidationReserve+time.Minute)
	defer cancel()
	attempt, cancelAttempt := branchAttemptContext(parent)
	defer cancelAttempt()
	parentDeadline, _ := parent.Deadline()
	attemptDeadline, ok := attempt.Deadline()
	if !ok || parentDeadline.Sub(attemptDeadline) != branchValidationReserve {
		t.Fatalf("attempt deadline=%v, parent=%v", attemptDeadline, parentDeadline)
	}
	cancelAttempt()
	if parent.Err() != nil {
		t.Fatal("exact-attempt cancellation also stopped final validation")
	}
}

func TestWatchedBranchDetailKeepsFailedCheckOnSameHead(t *testing.T) {
	watch := core.ProjectBranchWatch{Repository: "example/home", ProjectName: strings.Repeat("Project team ", 15)}
	sha := strings.Repeat("a", 40)
	detail := branchDetail(watch, strings.Repeat("tracked-branch-", 15), sha, sha, []string{"Unit checks", "Browser checks"})
	if len(detail) > 400 || !utf8.ValidString(detail) ||
		!strings.Contains(detail, "Unit checks, Browser checks failed.") ||
		!strings.Contains(detail, "fix the branch first.") {
		t.Fatalf("same-head detail lost failed checks or exceeded budget: %q", detail)
	}
}
