package instancehealth

import (
	"context"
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
	if !got.pending || got.checks != 2 || len(got.failed) != 0 {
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

func TestWatchedBranchSameWorkflowPreservesDistinctChecksAndStableNotice(t *testing.T) {
	failed := reviewprovider.CICheckRun{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "failure"}
	sameWorkflow := reviewprovider.CICheckRun{ID: 2, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "success"}
	otherWorkflow := reviewprovider.CICheckRun{ID: 3, SuiteID: 20, Name: "test", Status: "completed", Conclusion: "success"}
	runs := map[int64]reviewprovider.ActionsHeadRun{10: {CheckSuiteID: 10, WorkflowID: 100}, 20: {CheckSuiteID: 20, WorkflowID: 200}}
	before := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{failed}}, map[int64]reviewprovider.ActionsHeadRun{10: runs[10]})
	after := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{failed, sameWorkflow, otherWorkflow}}, runs)
	if after.pending || after.checks != 3 || len(after.failed) != 1 || slices.Equal(before.failed, after.failed) ||
		!sameBranchFailures(branchState{Failed: before.failed, FailedIDs: before.ids}, branchState{Failed: after.failed, FailedIDs: after.ids}) {
		t.Fatalf("distinct job verdict or stable failure identity lost: before=%+v after=%+v", before, after)
	}
}

type exactBranchAttemptFixture struct {
	BranchCIReader
	observed reviewprovider.ActionsRunObservation
}

func (f exactBranchAttemptFixture) ObserveActionsRunAttempt(_ context.Context, _ string, _, _, _ int64) (reviewprovider.ActionsRunObservation, error) {
	return f.observed, nil
}

func TestWatchedBranchDoesNotUseOldCheckForCompletedRerun(t *testing.T) {
	for _, conclusion := range []string{"failure", "success"} {
		t.Run(conclusion, func(t *testing.T) {
			stale := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
				{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "success"},
			}}
			run := reviewprovider.ActionsHeadRun{
				ID: 10, CheckSuiteID: 10, WorkflowID: 100, RunNumber: 20, RunAttempt: 2,
				RepositoryID: 1, Repository: "owner/repo", HeadSHA: "head", Event: "push",
				Status: "completed", Conclusion: conclusion,
			}
			runs := map[int64]reviewprovider.ActionsHeadRun{10: run}
			p := exactBranchAttemptFixture{observed: reviewprovider.ActionsRunObservation{Run: run, Jobs: []reviewprovider.ActionsJob{
				{ID: 2, CheckRunID: 2, Name: "test", HeadSHA: "head", Status: "completed", Conclusion: conclusion},
			}}}
			inv, ok := qualifyBranchReruns(t.Context(), p, stale, runs)
			v := verdictOf(inv, runs)
			if !ok || v.checks != 1 || (len(v.failed) == 1) != (conclusion == "failure") || (conclusion == "success" && v.pending) ||
				len(inv.Checks) != 1 || inv.Checks[0].ID != 2 {
				t.Fatalf("exact attempt not used: ok=%t verdict=%+v", ok, v)
			}
			p.observed.Run.RunAttempt = 3
			if _, ok := qualifyBranchReruns(t.Context(), p, stale, runs); ok {
				t.Fatal("moved attempt accepted")
			}
		})
	}
}

func TestChangedBranchWatchRefusesOnlyItsOwnObservations(t *testing.T) {
	old := []core.ProjectBranchWatch{
		{ProjectID: "changed", RepositoryID: 1, Repository: "owner/changed", Branches: []string{"old"}},
		{ProjectID: "stable", RepositoryID: 2, Repository: "owner/stable", Branches: []string{"main"}},
	}
	current := []core.ProjectBranchWatch{
		old[1],
		{ProjectID: "changed", RepositoryID: 1, Repository: "owner/changed", Branches: []string{"new"}},
	}
	f := finding{ok: true, keep: map[string]bool{}, problems: []observation{
		{subject: "changed old"}, {subject: "stable main"},
	}}
	stored := map[string]string{"changed earlier": "previous"}
	upserts := map[string]string{"changed old": "stale", "stable main": "fresh"}
	discardStaleBranchObservations(&f, old, current, stored, upserts)
	if !f.ok || len(f.problems) != 1 || f.problems[0].subject != "stable main" ||
		len(upserts) != 1 || upserts["stable main"] != "fresh" || f.keep["stable main"] {
		t.Fatalf("unrelated observation was lost: %+v, %v", f, upserts)
	}
	for _, subject := range []string{"changed old", "changed new", "changed earlier"} {
		if !f.keep[subject] {
			t.Errorf("changed watch subject %q not retained", subject)
		}
	}
}
