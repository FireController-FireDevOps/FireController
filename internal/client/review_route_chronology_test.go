package client

import "testing"

func TestReviewRouteChronology(t *testing.T) {
	const first = "2026-12-11T12:00:00Z"
	const middle = "2026-12-12T12:00:00Z"
	const last = "2026-12-13T12:00:00Z"
	for _, tc := range []struct {
		name, created, updated, decided, fixed string
		want                                   bool
	}{
		{"empty optional", first, last, "", "", true},
		{"same instant", middle, middle, middle, middle, true},
		{"ordered", first, last, middle, last, true},
		{"reversed interval", last, first, "", "", false},
		{"decision before interval", middle, last, first, "", false},
		{"fix after interval", first, middle, first, last, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := validRouteChronology(tc.created, tc.updated, tc.decided, tc.fixed); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReviewRouteEntryRejectsSelfAndStaleDecision(t *testing.T) {
	e := ReviewRouteEntry{
		ID: "review_route_0123456789abcdef0123456789abcdef", ProjectID: "project-one", Revision: 2,
		Title: "Follow up", RoutingReason: "Separate change", RoutingActorID: "worker-one",
		OriginPullNumber: 2, TargetPullNumber: 3, Disposition: "deferred", ActorID: "worker-one", Reason: "Later",
		CreatedAt: "2026-12-10T00:00:00Z", UpdatedAt: "2026-12-11T00:00:00Z", DecidedAt: "2026-12-11T00:00:00Z",
	}
	if !validRouteEntry(e, e.ID, e.ProjectID) {
		t.Fatal("valid deferred entry rejected")
	}
	e.TargetPullNumber = 2
	if validRouteEntry(e, e.ID, e.ProjectID) {
		t.Fatal("self route accepted")
	}
	e.TargetPullNumber = 3
	e.DecidedAt = "2026-12-09T00:00:00Z"
	if validRouteEntry(e, e.ID, e.ProjectID) {
		t.Fatal("decision before entry creation accepted")
	}
}

func TestDeferredRouteReadAndDecision(t *testing.T) {
	r := ReviewFindingRoute{
		ID: "review_route_0123456789abcdef0123456789abcdef", Revision: 2, State: "active",
		TargetPullNumber: 3, Disposition: "deferred", Actor: "worker-one",
		Reason: "Later", DecidedAt: "2026-12-11T00:00:00Z",
	}
	if !validFindingRoute(r) {
		t.Fatal("deferred route rejected")
	}
	r.Reason = ""
	if validFindingRoute(r) {
		t.Fatal("deferred without reason")
	}
	r.Reason, r.FixSHA, r.FixedAt, r.ProofNote = "Later", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", r.DecidedAt, "test"
	if validFindingRoute(r) {
		t.Fatal("deferred with fix")
	}
	if ValidateReviewRouteDecisionRequest(ReviewRouteDecisionRequest{ExpectedRevision: 1, Disposition: "deferred", Reason: "Later"}) != nil {
		t.Fatal("deferred decision rejected")
	}
}
