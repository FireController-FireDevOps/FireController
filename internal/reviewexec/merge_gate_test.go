package reviewexec

import (
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestMergeGateUsesLaneCompletionAcrossComparisonChanges(t *testing.T) {
	f, attempt, evidence, plan := coverageFixture(t, 0, false)
	assessmentPolicy(t, f, 1, []string{"cli"})
	number := plan.Pull.Number
	project, err := f.e.MergeGateProject(t.Context(), attemptProject)
	if err != nil {
		t.Fatal(err)
	}
	assertReasons := func(number int64, want ...string) {
		t.Helper()
		got, err := f.e.MergeGateReviewReasons(t.Context(), project, number)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("merge gate reasons %v, want %v: %v", got, want, err)
		}
	}
	assertReasons(number, "review_operation_pending")
	coverageFinalize(t, f, attempt, evidence, 0)
	assertReasons(number)

	grant := roundGrant(t, f, number, "cli", 0, 1, 1, "gate-review-grant")
	assertReasons(number, "review_rounds_pending")
	_, err = f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "gate-close-lane", number, "cli",
		RoundControlRequest{ExpectedRevision: &grant.Revision, Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	assertReasons(number)

	const other = 4
	assertReasons(other, "review_rounds_pending")
	assertReasons(3, "review_configuration_changed")
	zero := int64(0)
	_, err = f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "gate-close-unreviewed-lane", other, "cli",
		RoundControlRequest{ExpectedRevision: &zero, Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	assertReasons(other)

	// Work routed out of a PR, unassigned or to another PR, does not hold it.
	// Work routed to it does.
	routeEntryCreate(t, f, "gate-unassigned-out", RouteEntryRequest{Unassigned: true, Title: "Backlog gap", OriginPullNumber: number, Reason: "No receiver yet"})
	routeEntryCreate(t, f, "gate-assigned-out", RouteEntryRequest{Title: "Gap for the next PR", OriginPullNumber: number, TargetPullNumber: other, Reason: "Next PR owns it"})
	assertReasons(number)
	assertReasons(other, "routed_findings_pending")

	assessmentPolicy(t, f, 2, []string{"cli", "hosted"})
	assertReasons(number, "review_configuration_changed")
}

// A run that waits for a deployment approval may never go on, so it must not
// stop the gate from starting the required check.
func TestCIWaitsOnlyForWorkflowsThatWillGoOn(t *testing.T) {
	for status, waits := range map[string]bool{"queued": true, "in_progress": true, "waiting": false, "completed": false} {
		o := reviewprovider.CIObservation{State: "unproven", Reason: "ci_required_checks_unproven",
			Actions: &reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{{Event: "pull_request", Status: status}}}}
		o.Assessment.Checks = []reviewprovider.RequiredCIAssessmentCheck{{Context: "Test", State: "unproven", Reason: "ci_required_check_missing"}}
		if CIWaitingForRequiredWorkflow(o) != waits {
			t.Errorf("%s: want waiting %t", status, waits)
		}
	}
}
