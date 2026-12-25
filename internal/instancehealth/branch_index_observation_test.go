package instancehealth

import (
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestRedConfirmationKeepsExactRerunWhenOlderCheckFirstAppears(t *testing.T) {
	exact := reviewprovider.CICheckRun{ID: 27, SuiteID: 10, Name: "build", Status: "completed", Conclusion: "failure"}
	older := reviewprovider.CICheckRun{ID: 17, SuiteID: 10, Name: "build", Status: "completed", Conclusion: "success"}
	conflict := exact
	conflict.Conclusion = "success"
	for _, tc := range []struct {
		name    string
		final   []reviewprovider.CICheckRun
		changed bool
		want    []reviewprovider.CICheckRun
	}{
		{"prior attempt only", []reviewprovider.CICheckRun{older}, false, []reviewprovider.CICheckRun{exact}},
		{"matching check confirms exact failure", []reviewprovider.CICheckRun{older, exact}, false, []reviewprovider.CICheckRun{exact}},
		{"matching check contradicts exact failure", []reviewprovider.CICheckRun{older, conflict}, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{exact}}
			runs := map[int64]reviewprovider.ActionsHeadRun{10: {
				CheckSuiteID: 10, WorkflowID: 100, RunAttempt: 2, Status: "completed", Conclusion: "failure",
			}}
			got, changed := discardSupersededRedChecks(inv, runs, nil, tc.final)
			if changed != tc.changed || !slices.Equal(got.Checks, tc.want) {
				t.Fatalf("changed=%t, surviving checks=%+v; want changed=%t checks=%+v", changed, got.Checks, tc.changed, tc.want)
			}
		})
	}
}

func TestRedConfirmationRetainsHistoryWhenPassingFirstAttemptLosesOnlyIndexedCheck(t *testing.T) {
	pass := reviewprovider.CICheckRun{ID: 17, SuiteID: 10, Name: "build", Status: "completed", Conclusion: "success"}
	inv := reviewprovider.CIResultInventory{
		Checks:   []reviewprovider.CICheckRun{pass},
		Statuses: []reviewprovider.CICommitStatus{{ID: 8, Context: "B", State: "failure"}},
	}
	state := branchState{Failed: []string{"A", "B"}, FailedIDs: []string{"status:a", "status:b"}}
	for _, tc := range []struct {
		name    string
		final   []reviewprovider.CICheckRun
		pending bool
		want    []string
	}{
		{"passing check disappeared", []reviewprovider.CICheckRun{}, true, []string{"A", "B"}},
		{"passing check still present", []reviewprovider.CICheckRun{pass}, false, []string{"B"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := map[int64]reviewprovider.ActionsHeadRun{10: {
				CheckSuiteID: 10, WorkflowID: 100, RunAttempt: 1, Status: "completed", Conclusion: "success",
			}}
			got, changed := discardSupersededRedChecks(inv, runs, inv.Checks, tc.final)
			v := verdictOf(got, runs)
			v.pending = v.pending || changed
			if v.pending != tc.pending || !slices.Equal(v.failed, []string{"B"}) {
				t.Fatalf("independent proof lost or classified incorrectly: %+v", v)
			}
			if retained := withBranchFailureVerdict(state, v).Failed; !slices.Equal(retained, tc.want) {
				t.Fatalf("retained %v, want %v", retained, tc.want)
			}
		})
	}
}
