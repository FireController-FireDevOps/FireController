package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestMergeGateUsesLaneCompletionAcrossComparisonChanges(t *testing.T) {
	f, attempt, evidence, plan := coverageFixture(t, 0, false)
	assessmentPolicy(t, f, 1, []string{"cli"}, []string{})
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

	// An open subagent finding holds the PR after its lanes close; settling it
	// releases the PR.
	const base = "/api/v1/projects/" + attemptProject + "/reviews"
	mux := http.NewServeMux()
	reviews.Register(mux, f.store, reviews.Readers{WakeMergeGate: f.e.WakeMergeGate})
	f.handler = mux
	report := f.request("POST", base+"/subagent-reports", f.writer, "gate-subagent", encoded(reviews.SubagentRecordRequest{
		PullNumber: number, HeadSHA: plan.Pull.HeadSHA, Reviewer: "Synthetic reviewer", Scope: "Merge gate",
		StartedAt: "2026-01-01T01:00:00Z", FinishedAt: "2026-01-01T01:02:00Z",
		Findings: []reviews.SubagentFindingInput{{Title: "Open finding", Detail: "Synthetic", Severity: "high"}}}))
	var recorded reviews.SubagentReceipt
	if report.Code != 201 || json.Unmarshal(report.Body.Bytes(), &recorded) != nil {
		t.Fatal(report.Code, report.Body.String())
	}
	assertReasons(number, "review_evidence_pending")
	rejected := f.request("POST", base+"/subagent-reports/"+recorded.ID+"/updates", f.writer, "gate-subagent-settle",
		`{"expected_revision":`+strconv.FormatInt(recorded.Revision, 10)+`,"decisions":[{"finding":0,"disposition":"rejected","reason":"Synthetic"}]}`)
	if rejected.Code != 201 && rejected.Code != 200 {
		t.Fatal(rejected.Code, rejected.Body.String())
	}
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

	assessmentPolicy(t, f, 2, []string{"cli", "hosted"}, []string{})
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

// Work routed out of a PR does not hold it. Work routed to it does, until its
// receiver settles it. Each committed change wakes the gate.
func TestMergeGateHoldsOnlyTheReceiverOfRoutedWork(t *testing.T) {
	f, _, id := routeFixture(t, 1)
	source := int64(2)
	project, err := f.e.MergeGateProject(t.Context(), attemptProject)
	if err != nil {
		t.Fatal(err)
	}
	routed := func(number int64) bool {
		t.Helper()
		var reason string
		err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			reason, err = mergeGatePullReviewReason(ctx, tx, project, Policy{RequiredChannels: []string{"cli"}}, number)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return reason == "routed_findings_pending"
	}
	mergeGateWoken(f)
	created := routeCreate(t, f, id, "gate-route", routeRequest(0, 0, 4))
	if !mergeGateWoken(f) || !routed(4) || routed(source) {
		t.Fatal("a routed finding must hold its receiver only, and wake the gate")
	}
	routeDecision(t, f, created.ID, "gate-accept", 1, "accepted")
	if !mergeGateWoken(f) || !routed(4) {
		t.Fatal("an accepted finding holds until it is fixed")
	}
	routeFix(t, f, created.ID, "gate-fix", 2, "", strings.Repeat("a", 40))
	if !mergeGateWoken(f) || routed(4) {
		t.Fatal("a recorded fix must release its receiver and wake the gate")
	}
	if _, err := f.e.DecideFindingRoute(t.Context(), f.scope(t, attemptProject, f.writer, false), "gate-stale", created.ID,
		FindingRouteDecisionRequest{ExpectedRevision: adjudicationRevision(1), Disposition: "rejected", Reason: "Stale"}); err == nil || mergeGateWoken(f) {
		t.Fatal("a refused change must not wake the gate")
	}
}

func TestMergeGateHoldTextNamesEveryReason(t *testing.T) {
	seen := map[string]bool{}
	for _, reason := range []string{"review_rounds_pending", "review_evidence_pending", "review_operation_pending", "routed_findings_pending",
		"source_obligations_pending", "review_configuration_changed", "review_policy_unconfigured"} {
		text, _ := MergeGateHoldText([]string{reason})
		if text == "" || seen[text] || strings.Contains(text, "cannot name") {
			t.Fatalf("%s: %q", reason, text)
		}
		seen[text] = true
	}
	if text, failed := MergeGateHoldText([]string{"unknown"}); failed || !strings.Contains(text, "cannot name") {
		t.Fatal(text, failed)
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
