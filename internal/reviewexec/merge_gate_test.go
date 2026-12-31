package reviewexec

import (
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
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

func mergeGateWoken(f *attemptFixture) bool {
	select {
	case <-f.e.MergeGateWake():
		return true
	default:
		return false
	}
}

// A Hosted review nobody asked FireController for still has findings to settle,
// even when this PR's own lanes are closed. Seeing and settling it wake the gate.
func TestMergeGateHoldsForAnUnsettledExternalHostedReview(t *testing.T) {
	f, schedule, _ := lifecycleFixture(t)
	assessmentPolicy(t, f, 1, []string{"cli", "hosted"})
	zero := int64(0)
	for _, channel := range []string{"cli", "hosted"} {
		if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "external-gate-close-"+channel, 2, channel,
			RoundControlRequest{ExpectedRevision: &zero, Action: "close"}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		project, err := f.e.MergeGateProject(t.Context(), attemptProject)
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.e.MergeGateReviewReasons(t.Context(), project, 2)
		if err != nil || strings.Join(got, ",") != want {
			t.Fatalf("merge gate reasons %v, want %q: %v", got, want, err)
		}
	}
	check("")
	mergeGateWoken(f)
	lifecycleTick(t, f, schedule, externalReader(externalSnapshot(1, strings.Repeat("a", 40))))
	check("review_evidence_pending")
	if !mergeGateWoken(f) {
		t.Fatal("a new external result did not wake the gate")
	}
	var history reviews.RunsResponse
	projectionRead(t, f, "/pulls/2/runs", &history)
	count := false
	batch := ExternalHostedSettlement{CountRound: &count}
	for _, run := range history.Items {
		batch.Runs = append(batch.Runs, ExternalHostedSelectedRun{RunID: run.ID, Findings: []ExternalHostedDecision{}})
	}
	if _, err := f.e.SettleExternalHosted(t.Context(), f.scope(t, attemptProject, f.writer, false), "external-gate-settle", 2, batch); err != nil {
		t.Fatal(err)
	}
	check("")
	if !mergeGateWoken(f) {
		t.Fatal("settling the external result did not wake the gate")
	}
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

// A review started for a PR by number holds it while it waits to become an
// operation. One that names no PR holds none, and settling either wakes the gate.
func TestMergeGateHoldsForAReviewStillBeingSelected(t *testing.T) {
	for _, named := range []bool{true, false} {
		f := selectionFixture(t)
		assessmentPolicy(t, f, 1, []string{"cli", "hosted"})
		zero := int64(0)
		for _, channel := range []string{"cli", "hosted"} {
			if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "selection-gate-close-"+channel, 2, channel,
				RoundControlRequest{ExpectedRevision: &zero, Action: "close"}); err != nil {
				t.Fatal(err)
			}
		}
		project, err := f.e.MergeGateProject(t.Context(), attemptProject)
		if err != nil {
			t.Fatal(err)
		}
		check := func(want string) {
			t.Helper()
			got, err := f.e.MergeGateReviewReasons(t.Context(), project, 2)
			if err != nil || strings.Join(got, ",") != want {
				t.Fatalf("named %t: merge gate reasons %v, want %q: %v", named, got, want, err)
			}
		}
		check("")
		want := ""
		var expected *int64
		if named {
			number := int64(2)
			expected, want = &number, "review_operation_pending"
		}
		selectionEnqueue(t, f, "gate-selection", "cli", expected)
		check(want)
		mergeGateWoken(f)
		// No source reader is configured, so the selection settles as held.
		if _, err := f.e.runNext(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		check("")
		if !mergeGateWoken(f) {
			t.Fatal("a settled selection did not wake the gate")
		}
	}
}
