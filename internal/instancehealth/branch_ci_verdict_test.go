package instancehealth

import (
	"slices"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/reviewprovider"
)

func TestWatchedBranchVerdictKeepsSameNamedWorkflowJobsDistinct(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	checks := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: now},
		{ID: 2, SuiteID: 20, Name: "test", Status: "completed", Conclusion: "success", CompletedAt: now.Add(time.Minute)},
		{ID: 3, SuiteID: 30, Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: now.Add(2 * time.Minute)},
	}}
	runs := reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{
		{CheckSuiteID: 10, WorkflowID: 100, Event: "push", HeadBranch: "develop"},
		{CheckSuiteID: 20, WorkflowID: 200, Event: "push", HeadBranch: "develop"},
		{CheckSuiteID: 30, WorkflowID: 300, Event: "pull_request", HeadBranch: "develop"},
	}}
	own, workflows, ok := ownChecks(checks, runs, "develop")
	if !ok {
		t.Fatal("ordinary push workflow identity refused")
	}
	got := verdictOf(own, workflows)
	if got.pending || got.checks != 2 || !slices.Equal(got.failed, []string{"test (workflow 100)"}) {
		t.Fatalf("distinct failure hidden: %+v", got)
	}

	checks.Checks = append(checks.Checks, reviewprovider.CICheckRun{ID: 4, SuiteID: 40, Name: "test", Status: "completed", Conclusion: "success", CompletedAt: now.Add(3 * time.Minute)})
	runs.Runs = append(runs.Runs, reviewprovider.ActionsHeadRun{CheckSuiteID: 40, WorkflowID: 100, Event: "push", HeadBranch: "develop"})
	own, workflows, ok = ownChecks(checks, runs, "develop")
	if !ok {
		t.Fatal("ordinary workflow rerun refused")
	}
	got = verdictOf(own, workflows)
	if got.pending || got.checks != 2 || len(got.failed) != 0 {
		t.Fatalf("same workflow rerun failed to replace prior job: %+v", got)
	}
}

func TestWatchedBranchVerdictPrefersCurrentRunAndUntimedCheck(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	checks := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "success", CompletedAt: now},
		{ID: 2, SuiteID: 10, Name: "test", Status: "queued"},
	}}
	old := reviewprovider.ActionsHeadRun{CheckSuiteID: 10, WorkflowID: 100, RunNumber: 10, RunAttempt: 1, Status: "completed"}
	newer := reviewprovider.ActionsHeadRun{CheckSuiteID: 20, WorkflowID: 100, RunNumber: 11, RunAttempt: 1, Status: "completed"}
	got := verdictOf(checks, map[int64]reviewprovider.ActionsHeadRun{10: old})
	if !got.pending || got.checks != 1 || len(got.failed) != 0 {
		t.Fatalf("new pending check was lost: %+v", got)
	}
	checks.Checks[1] = reviewprovider.CICheckRun{ID: 2, SuiteID: 20, Name: "test", Status: "completed", Conclusion: "action_required", CompletedAt: now.Add(-time.Minute)}
	got = verdictOf(checks, map[int64]reviewprovider.ActionsHeadRun{10: old, 20: newer})
	if got.pending || !slices.Equal(got.failed, []string{"test"}) {
		t.Fatalf("older timestamps or action_required misclassified result: %+v", got)
	}
	checks.Checks = checks.Checks[:1]
	newer.Status = "queued"
	got = verdictOf(checks, map[int64]reviewprovider.ActionsHeadRun{10: old, 20: newer})
	if !got.pending || len(got.failed) != 0 {
		t.Fatalf("stale successful check cleared a current pending workflow: %+v", got)
	}
	// A rerun on the same suite is also pending even before its new check is indexed.
	old.RunAttempt = 2
	old.Status = "in_progress"
	got = verdictOf(checks, map[int64]reviewprovider.ActionsHeadRun{10: old})
	if !got.pending {
		t.Fatalf("same-suite rerun could clear warning: %+v", got)
	}
}

func TestWatchedBranchReadOrderDoesNotStarveTail(t *testing.T) {
	m := &Monitor{}
	watches := []core.ProjectBranchWatch{{ProjectID: "first", Branches: []string{"main", "develop"}}, {ProjectID: "second", Branches: []string{"trunk"}}}
	for _, want := range []string{"main", "develop", "trunk", "main"} {
		got := m.branchWatchOrder(watches)
		if len(got) != 3 || got[0].branch != want {
			t.Fatalf("next first read = %+v, want %q", got, want)
		}
	}
}
