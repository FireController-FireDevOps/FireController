package reviewprovider

import "testing"

func TestMainJobPRAttributionRequiresBothInventories(t *testing.T) {
	target := ciObservationTarget()
	run := latestActionsRun(71, 40, 1)
	run.Event = "pull_request"
	run.namedPull = namedRunPull{target.PullNumber, target.RepositoryID, target.HeadSHA, target.BaseSHA, target.BaseRef}
	noAssociation := run
	noAssociation.namedPull = namedRunPull{}
	for _, tc := range []struct {
		name        string
		first, last ActionsHeadRun
		want        bool
	}{
		{"bound in both", run, run, true},
		{"first only", run, noAssociation, false},
		{"last only", noAssociation, run, false},
		{"head-only in both", noAssociation, noAssociation, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after := latestActionsFixture(), latestActionsFixture()
			before.Runs, after.Runs = []ActionsHeadRun{tc.first}, []ActionsHeadRun{tc.last}
			if !sameCIActions(before, after) {
				t.Fatal("fixture must have unchanged ordinary inventory")
			}
			bound := make(map[[3]int64]bool)
			recordMainJobPRAttribution(bound, before, after, target)
			if got := bound[[3]int64{run.WorkflowID, run.ID, run.RunAttempt}]; got != tc.want {
				t.Fatalf("attribution = %t, want %t", got, tc.want)
			}
		})
	}
}
