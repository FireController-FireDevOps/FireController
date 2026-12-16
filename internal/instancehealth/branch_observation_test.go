package instancehealth

import (
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestWatchedBranchObservationRetainsIndependentRed(t *testing.T) {
	head := strings.Repeat("a", 40)
	watch := core.ProjectBranchWatch{Repository: "example/project", RepositoryID: 7}
	run := func(suite, workflow, number, attempt int64, branch, status string) reviewprovider.ActionsHeadRun {
		return reviewprovider.ActionsHeadRun{ID: suite, CheckSuiteID: suite, WorkflowID: workflow, RunNumber: number, RunAttempt: attempt,
			Repository: watch.Repository, RepositoryID: watch.RepositoryID, HeadSHA: head, HeadBranch: branch, Event: "push", Status: status, Conclusion: "success"}
	}
	runs := reviewprovider.ActionsHeadInventory{Repository: watch.Repository, RepositoryID: watch.RepositoryID, HeadSHA: head,
		Runs: []reviewprovider.ActionsHeadRun{run(10, 1, 1, 1, "main", "completed"), run(11, 1, 2, 1, "main", "queued"),
			run(12, 2, 1, 1, "main", "completed"), run(13, 3, 1, 2, "main", "completed"), run(14, 4, 1, 1, "other", "completed")}}
	inv := reviewprovider.CIResultInventory{}
	for i, label := range []string{"old run", "new queued", "independent", "same-suite history", "other branch"} {
		inv.Checks = append(inv.Checks, reviewprovider.CICheckRun{ID: int64(i + 1), SuiteID: int64(i + 10), HeadSHA: head, Name: label, Status: "completed", Conclusion: "failure"})
	}
	got, pending := watchedPushChecks(inv, runs, watch, "main", head)
	if v := verdictOf(got); !pending || !reflect.DeepEqual(v.failed, []string{"independent"}) {
		t.Fatalf("unproven and unrelated checks affected exact red: pending=%v verdict=%+v", pending, v)
	}
	failedWorkflow := runs
	failedWorkflow.Runs = append([]reviewprovider.ActionsHeadRun(nil), runs.Runs[2])
	failedWorkflow.Runs[0].Conclusion = "failure"
	successfulJob := inv.Checks[2]
	successfulJob.Conclusion = "success"
	partial, pending := watchedPushChecks(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{successfulJob}}, failedWorkflow, watch, "main", head)
	if !pending || !verdictOf(partial).passed {
		t.Fatal("successful job was either erased or allowed to prove green for a failed workflow")
	}

	inv.Statuses = []reviewprovider.CICommitStatus{{ID: 1, Context: "Independent status", State: "failure"}}
	for _, bad := range []reviewprovider.ActionsHeadInventory{{}, {Repository: watch.Repository, RepositoryID: 8, HeadSHA: head}, {Repository: watch.Repository, RepositoryID: 7, HeadSHA: strings.Repeat("b", 40)}} {
		filtered, pending := watchedPushChecks(inv, bad, watch, "main", head)
		if got := verdictOf(filtered); !pending || !reflect.DeepEqual(got.failed, []string{"Independent status"}) {
			t.Fatalf("wrong/unavailable Actions inventory invalidated exact status: %+v", got)
		}
	}
}
