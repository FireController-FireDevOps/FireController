package instancehealth

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type unreadableAttempts struct{ BranchCIReader }

func (unreadableAttempts) ActionsRunAttempt(context.Context, reviewprovider.ActionsHeadRun) (reviewprovider.ActionsAttempt, error) {
	return reviewprovider.ActionsAttempt{}, errors.New("unavailable fixture")
}

func TestWatchedBranchObservationRetainsIndependentRed(t *testing.T) {
	head := strings.Repeat("a", 40)
	watch := core.ProjectBranchWatch{Repository: "example/project", RepositoryID: 7}
	run := func(suite, workflow, number, attempt int64, branch, status string) reviewprovider.ActionsHeadRun {
		return reviewprovider.ActionsHeadRun{ID: suite, CheckSuiteID: suite, WorkflowID: workflow, RunNumber: number, RunAttempt: attempt,
			Repository: watch.Repository, RepositoryID: watch.RepositoryID, HeadSHA: head, HeadBranch: branch, Event: "push", Status: status, Conclusion: "success"}
	}
	rerun := run(13, 3, 1, 2, "main", "completed")
	rerun.Conclusion = "failure"
	runs := reviewprovider.ActionsHeadInventory{Repository: watch.Repository, RepositoryID: watch.RepositoryID, HeadSHA: head,
		Runs: []reviewprovider.ActionsHeadRun{run(10, 1, 1, 1, "main", "completed"), run(11, 1, 2, 1, "main", "queued"),
			run(12, 2, 1, 1, "main", "completed"), rerun, run(14, 4, 1, 1, "other", "completed")}}
	inv := reviewprovider.CIResultInventory{}
	for i, label := range []string{"old run", "new queued", "independent", "same-suite history", "other branch"} {
		inv.Checks = append(inv.Checks, reviewprovider.CICheckRun{ID: int64(i + 1), SuiteID: int64(i + 10), HeadSHA: head, Name: label, Status: "completed", Conclusion: "failure"})
	}
	got, pending := watchedPushChecks(t.Context(), unreadableAttempts{}, inv, runs, watch, "main", head)
	if v := verdictOf(got); !pending || !reflect.DeepEqual(v.failed, []string{"independent"}) {
		t.Fatalf("unproven and unrelated checks affected exact red: pending=%v verdict=%+v", pending, v)
	}
	failedWorkflow := runs
	failedWorkflow.Runs = append([]reviewprovider.ActionsHeadRun(nil), runs.Runs[2])
	failedWorkflow.Runs[0].Conclusion = "failure"
	successfulJob := inv.Checks[2]
	successfulJob.Conclusion = "success"
	partial, pending := watchedPushChecks(t.Context(), unreadableAttempts{}, reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{successfulJob}}, failedWorkflow, watch, "main", head)
	if !pending || !verdictOf(partial).passed {
		t.Fatal("successful job was either erased or allowed to prove green for a failed workflow")
	}

	inv.Statuses = []reviewprovider.CICommitStatus{{ID: 1, Context: "Independent status", State: "failure"}}
	for _, bad := range []reviewprovider.ActionsHeadInventory{{}, {Repository: watch.Repository, RepositoryID: 8, HeadSHA: head}, {Repository: watch.Repository, RepositoryID: 7, HeadSHA: strings.Repeat("b", 40)}} {
		filtered, pending := watchedPushChecks(t.Context(), unreadableAttempts{}, inv, bad, watch, "main", head)
		if got := verdictOf(filtered); !pending || !reflect.DeepEqual(got.failed, []string{"Independent status"}) {
			t.Fatalf("wrong/unavailable Actions inventory invalidated exact status: %+v", got)
		}
	}
}

type statusOnlyBranchReader struct {
	BranchCIReader
	inventory reviewprovider.CIResultInventory
	runs      reviewprovider.ActionsHeadInventory
	err       error
	calls     int
}

func (r *statusOnlyBranchReader) CIResults(context.Context, string, string) (reviewprovider.CIResultInventory, error) {
	return r.inventory, nil
}

func (r *statusOnlyBranchReader) ActionsRunsForHead(context.Context, string, int64, string) (reviewprovider.ActionsHeadInventory, error) {
	r.calls++
	return r.runs, r.err
}

func TestWatchedBranchStatusOnlyGreenConfirmsExactPushInventory(t *testing.T) {
	head := strings.Repeat("a", 40)
	watch := core.ProjectBranchWatch{Repository: "example/project", RepositoryID: 7}
	empty := reviewprovider.ActionsHeadInventory{Repository: watch.Repository, RepositoryID: watch.RepositoryID, HeadSHA: head}
	run := reviewprovider.ActionsHeadRun{
		ID: 1, WorkflowID: 1, RunNumber: 1, RunAttempt: 1, CheckSuiteID: 2,
		Repository: watch.Repository, RepositoryID: watch.RepositoryID,
		HeadSHA: head, HeadBranch: "main", Event: "push", Status: "queued",
	}
	queued := empty
	queued.Runs = []reviewprovider.ActionsHeadRun{run}
	run.Status, run.Conclusion = "completed", "success"
	finished := empty
	finished.Runs = []reviewprovider.ActionsHeadRun{run}
	for _, tc := range []struct {
		name, status string
		runs         reviewprovider.ActionsHeadInventory
		err          error
		pending      bool
		calls        int
	}{
		{name: "confirmed status-only green", status: "success", runs: empty, calls: 1},
		{name: "queued push before first check", status: "success", runs: queued, pending: true, calls: 1},
		{name: "completed push missing exact check", status: "success", runs: finished, pending: true, calls: 1},
		{name: "inventory unavailable", status: "success", err: errors.New("unavailable fixture"), pending: true, calls: 1},
		{name: "already pending", status: "pending", pending: true},
		{name: "exact status failure", status: "failure"},
		{name: "empty feed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv := reviewprovider.CIResultInventory{Repository: watch.Repository, HeadSHA: head}
			if tc.status != "" {
				inv.Statuses = []reviewprovider.CICommitStatus{{ID: 1, Context: "External CI", State: tc.status}}
			}
			reader := &statusOnlyBranchReader{inventory: inv, runs: tc.runs, err: tc.err}
			got, ok := headVerdict(t.Context(), reader, watch, "main", head)
			if !ok || got.pending != tc.pending || reader.calls != tc.calls ||
				got.passed != (tc.status == "success") || (len(got.failed) != 0) != (tc.status == "failure") {
				t.Fatalf("verdict = %+v, readable = %v, Actions reads = %d", got, ok, reader.calls)
			}
		})
	}
}
