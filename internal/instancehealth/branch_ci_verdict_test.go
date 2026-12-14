package instancehealth

import (
	"slices"
	"testing"
	"time"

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
