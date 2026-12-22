package reviewexec

import (
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func headCIRun(id, workflow int64, status, conclusion string, minute int) reviewprovider.ActionsHeadRun {
	return reviewprovider.ActionsHeadRun{ID: id, WorkflowID: workflow, RunAttempt: 1, Event: "pull_request", Status: status, Conclusion: conclusion,
		CreatedAt: time.Date(2026, 12, 22, 4, minute, 0, 0, time.UTC)}
}

func headCIObservation(state string, checks []reviewprovider.RequiredCIAssessmentCheck, runs ...reviewprovider.ActionsHeadRun) reviewprovider.CIObservation {
	head := strings.Repeat("a", 40)
	return reviewprovider.CIObservation{
		Target:     reviewprovider.CITarget{HeadSHA: head},
		State:      state,
		Authority:  reviewprovider.RequiredCheckAuthority{State: "complete"},
		Assessment: reviewprovider.RequiredCIAssessment{State: state, Checks: checks},
		Actions:    &reviewprovider.ActionsHeadInventory{HeadSHA: head, Runs: runs},
	}
}

// FireController's own PRs: main also requires the review gate and an ancestry
// report, and stack PRs lack validate, so only the head's own runs say whether
// CI finished (22 Dec 2026: no CI message ever arrived).
func TestSettledHeadCIOnIntegrationProjects(t *testing.T) {
	checks := []reviewprovider.RequiredCIAssessmentCheck{
		{Context: "validate", AppID: actionsAppID, State: "unproven", Reason: "ci_required_check_missing"},
		{Context: reviewprovider.MergeGateContext, AppID: 7, State: "pending", StatusID: 1},
		{Context: "Develop contains head", AppID: actionsAppID, State: "failed", StatusID: 2},
	}
	for _, tc := range []struct {
		name string
		runs []reviewprovider.ActionsHeadRun
		want headCIResult
	}{
		{"nothing ran yet", nil, headCIResult{}},
		{"passed", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "success", 0)}, headCIResult{State: "success"}},
		{"failed", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "failure", 0)}, headCIResult{State: "failure"}},
		{"failed while another workflow runs is not settled", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "failure", 0), headCIRun(2, 2, "in_progress", "", 0)}, headCIResult{}},
		{"new run fails after a pass", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "success", 0), headCIRun(2, 1, "completed", "failure", 9)}, headCIResult{State: "failure", Unchanged: true}},
		{"new run fails after a failure", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "failure", 0), headCIRun(2, 1, "completed", "failure", 9)}, headCIResult{State: "failure"}},
		{"one real failure among reruns", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "success", 0), headCIRun(2, 1, "completed", "failure", 9), headCIRun(3, 2, "completed", "failure", 9)}, headCIResult{State: "failure"}},
	} {
		if got := settledHeadCI(headCIObservation("unproven", checks, tc.runs...), true); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	manual := headCIRun(1, 1, "completed", "failure", 0)
	manual.RunAttempt = 2
	if got := settledHeadCI(headCIObservation("unproven", checks, headCIRun(3, 1, "completed", "success", -5), manual), true); got != (headCIResult{State: "failure"}) {
		t.Error("a manual rerun that fails is a real failure", got)
	}
}

func TestSettledHeadCIOnRequiredChecks(t *testing.T) {
	check := func(name, state string, run int64) reviewprovider.RequiredCIAssessmentCheck {
		return reviewprovider.RequiredCIAssessmentCheck{Context: name, State: state, CheckRunID: run, RunID: run}
	}
	gate := reviewprovider.RequiredCIAssessmentCheck{Context: reviewprovider.MergeGateContext, State: "pending", StatusID: 1}
	runs := []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "success", 0), headCIRun(2, 1, "completed", "failure", 9), headCIRun(3, 2, "in_progress", "", 0)}
	for _, tc := range []struct {
		name, state string
		checks      []reviewprovider.RequiredCIAssessmentCheck
		want        headCIResult
	}{
		{"passed", "satisfied", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "satisfied", 1)}, headCIResult{State: "success"}},
		{"passed with the review gate open", "pending", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "satisfied", 1), gate}, headCIResult{State: "success"}},
		{"only the review gate is required", "pending", []reviewprovider.RequiredCIAssessmentCheck{gate}, headCIResult{}},
		{"a downgraded read proves nothing", "unproven", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "satisfied", 1)}, headCIResult{}},
		{"failed while another required check runs", "failed", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "failed", 9), check("Unit", "pending", 3)}, headCIResult{}},
		{"failed; optional workflow still running", "failed", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "failed", 9), check("Unit", "satisfied", 1)}, headCIResult{State: "failure"}},
		{"failed without a code change", "failed", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "failed", 2)}, headCIResult{State: "failure", Unchanged: true}},
	} {
		if got := settledHeadCI(headCIObservation(tc.state, tc.checks, runs...), false); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// A failed ancestry report must not end a CI wait while the head's own runs
// are still going (#223, 22 Dec 2026). A failed check run still ends it.
func TestCIWatchHoldsOnlyAnEarlyReport(t *testing.T) {
	report := reviewprovider.RequiredCIAssessmentCheck{Context: "Develop contains head", AppID: actionsAppID, State: "failed", StatusID: 2}
	external := reviewprovider.RequiredCIAssessmentCheck{Context: "ci/external", State: "failed", StatusID: 3}
	job := reviewprovider.RequiredCIAssessmentCheck{Context: "validate", AppID: actionsAppID, State: "failed", CheckRunID: 4}
	running, done := headCIRun(1, 1, "in_progress", "", 0), headCIRun(1, 1, "completed", "success", 0)
	for _, tc := range []struct {
		name   string
		checks []reviewprovider.RequiredCIAssessmentCheck
		run    reviewprovider.ActionsHeadRun
		want   bool
	}{
		{"report while CI runs", []reviewprovider.RequiredCIAssessmentCheck{report}, running, true},
		{"report after CI finished", []reviewprovider.RequiredCIAssessmentCheck{report}, done, false},
		{"external CI status", []reviewprovider.RequiredCIAssessmentCheck{external}, running, false},
		{"failed job", []reviewprovider.RequiredCIAssessmentCheck{report, job}, running, false},
	} {
		if got := ciWatchHoldsEarlyReport(headCIObservation("failed", tc.checks, tc.run)); got != tc.want {
			t.Errorf("%s: held %v, want %v", tc.name, got, tc.want)
		}
	}
}
