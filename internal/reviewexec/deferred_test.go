package reviewexec

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// A deferred finding is a closed decision: it finalizes the source like a
// rejection, carries no fix, and is listed until it is re-decided.
func TestDeferredFindingClosesAndIsListedUntilRedecided(t *testing.T) {
	f, a, evidence := projectionFixture(t)
	adjudicationComplete(t, f, a)
	run := projectionRun(evidence)
	projectionPublish(t, f, reviews.NativePublication{Pull: projectionPull(2), Run: &run})

	// A high finding still needs fixing, so it is routed or fixed, never deferred.
	_, err := f.e.DecideReviewFinding(context.Background(), f.scope(t, attemptProject, f.writer, false), "defer-high", evidence.ID, FindingDecisionRequest{ExpectedRevision: adjudicationRevision(0), Finding: 0, Disposition: "deferred", Reason: "Not now"})
	attemptCode(t, err, "defer_refused")
	adjudicationDecide(t, f, evidence.ID, "defer-1", 0, 1, "deferred")
	adjudicationDecide(t, f, evidence.ID, "reject-0", 1, 0, "rejected")
	got := adjudicationRead(t, f, evidence.ID)
	if !got.Finalized || *got.FrozenCounts != (FindingCounts{Found: 2}) || got.Findings[1].Disposition != "deferred" {
		t.Fatal("deferred decision did not close the source like a rejection", got)
	}
	scope := f.scope(t, attemptProject, f.writer, false)
	_, err = f.e.RecordFindingFix(context.Background(), scope, "fix-deferred", evidence.ID, FindingFixRequest{ExpectedRevision: adjudicationRevision(got.Revision), Finding: 1, ExpectedSHA: adjudicationSHA(""), FixSHA: "0123456789abcdef0123456789abcdef01234567", ProofNote: "proof"})
	attemptCode(t, err, "review_conflict")

	var list reviews.DeferredFindings
	projectionRead(t, f, "/deferred", &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].PullNumber != 2 || list.Items[0].Finding != 1 || list.Items[0].SourceRunID != evidence.ID || list.Items[0].Reason == "" {
		t.Fatal("deferred finding not listed", list)
	}
	projectionRead(t, f, "/deferred?pull_number=3", &list)
	if list.Total != 0 || len(list.Items) != 0 {
		t.Fatal("PR filter leaked another PR's deferred finding", list)
	}

	entry := routeEntryCreate(t, f, "old-entry", RouteEntryRequest{Title: "Rejected route", Unassigned: true, OriginPullNumber: 2, Reason: "Other work"})
	routeDecision(t, f, entry.ID, "old-rejected", 1, "rejected")
	if gaps, err := f.e.KnownRouteGaps(t.Context(), attemptProject, 2, 1); err != nil || len(gaps) != 1 || gaps[0].Status != "deferred" {
		t.Fatal("rejected entry displaced a deferred finding", gaps, err)
	}
	adjudicationDecide(t, f, evidence.ID, "collect-1", got.Revision, 1, "accepted")
	projectionRead(t, f, "/deferred", &list)
	if list.Total != 0 || len(list.Items) != 0 {
		t.Fatal("a re-decided finding stayed in the deferred list", list)
	}

	// Later CLI reviews are told about a rejected finding, but not a major one.
	adjudicationDecide(t, f, evidence.ID, "reject-1", got.Revision+1, 1, "rejected")
	gaps, err := f.e.KnownRouteGaps(t.Context(), attemptProject, 2, 50)
	if err != nil || len(gaps) != 2 || gaps[1].Title != evidence.Capture.Review.Findings[1].Title || gaps[0].Status != rejectedStatus || gaps[1].Status != rejectedStatus {
		t.Fatal(gaps, err)
	}
}

// Retained imported decisions can be read without changing the local writer's
// supported decision vocabulary or triggering a new provider operation.
func TestDeferredFindingReadUsesCurrentVersionAndProjectPull(t *testing.T) {
	f, _, evidence := projectionFixture(t)
	run := projectionRun(evidence)
	first := &run.Findings[0]
	first.Disposition, first.DecisionReason, first.Actor, first.DecidedAt = "deferred", "Useful later", "reviewer", run.FinishedAt
	run.Channel = "manual"
	publish := func(rev int64) {
		t.Helper()
		pull := projectionPull(2)
		pull.Runs = []reviews.RunInput{run}
		req := reviews.ObservationRequest{ExpectedRevision: &rev, RepositoryID: 801, Source: "deferred-retained-fixture", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Queue: []reviews.PullInput{pull}}
		w := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, fmt.Sprintf("deferred-retained-fixture-%d", rev), encoded(req))
		if w.Code != 201 {
			t.Fatalf("publish version %d: %d %s", rev, w.Code, w.Body.String())
		}
	}
	publish(0)
	var list reviews.DeferredFindings
	projectionRead(t, f, "/deferred?pull_number=2", &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].PullNumber != 2 || list.Items[0].SourceRunID != evidence.ID || list.Items[0].Reason != "Useful later" {
		t.Fatal("missing exact retained decision", list)
	}
	projectionRead(t, f, "/deferred?pull_number=3", &list)
	if list.Total != 0 || len(list.Items) != 0 {
		t.Fatal("PR filter included another PR", list)
	}
	first.Disposition, first.DecisionReason = "rejected", "No longer applicable"
	publish(1)
	projectionRead(t, f, "/deferred", &list)
	if list.Total != 0 || len(list.Items) != 0 {
		t.Fatal("obsolete finding version remained visible", list)
	}

	first.Disposition, first.DecisionReason, first.Actor, first.DecidedAt = "routed", "", "", ""
	first.Route = &reviews.FindingRoute{
		ID: "review_route_00000000000000000000000000000001", TargetPullNumber: 3,
		Revision: 1, State: "active", Disposition: "deferred",
		Reason: "Defer at target", Actor: "reviewer", DecidedAt: run.FinishedAt,
	}
	publish(2)
	projectionRead(t, f, "/deferred?pull_number=3", &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].RouteID != first.Route.ID {
		t.Fatal("active routed deferral missing from target", list)
	}

	first.Route.State, first.Route.Revision = "superseded", 2
	publish(3)
	for _, path := range []string{"/deferred", "/deferred?pull_number=2", "/deferred?pull_number=3"} {
		projectionRead(t, f, path, &list)
		if list.Total != 0 || len(list.Items) != 0 {
			t.Fatalf("superseded routed deferral visible on %s: %+v", path, list)
		}
	}
}

// A receiving PR cannot defer a routed high finding either; a low one it can.
func TestRoutedHighFindingCannotBeDeferred(t *testing.T) {
	f, _, evidence := routeFixture(t, 2)
	high := routeCreate(t, f, evidence, "route-high", FindingRouteRequest{ExpectedRevision: adjudicationRevision(0), Finding: 0, TargetPullNumber: 4, Reason: "PR 4 owns it"})
	low := routeCreate(t, f, evidence, "route-low", FindingRouteRequest{ExpectedRevision: adjudicationRevision(1), Finding: 1, Unassigned: true, Reason: "Someone later"})
	_, err := f.e.DecideFindingRoute(t.Context(), f.scope(t, attemptProject, f.writer, false), "defer-high", high.ID, FindingRouteDecisionRequest{ExpectedRevision: adjudicationRevision(1), Disposition: "deferred", Reason: "Not now"})
	attemptCode(t, err, "defer_refused")
	routeDecision(t, f, low.ID, "defer-low", 1, "deferred")
}
