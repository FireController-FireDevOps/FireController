package reviewexec

import (
	"errors"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Several findings routed from one read each move the revision on; the refusal
// has to say so, or an agent resends the same stale revision for every one.
func TestRouteRefusalsNameTheCurrentRevision(t *testing.T) {
	f, _, id := adjudicationFixture(t, 2, false)
	writer := f.scope(t, attemptProject, f.writer, false)
	stale := func(err error, reason string, revision int64) {
		t.Helper()
		var failure *core.Error
		if !errors.As(err, &failure) || failure.Code != "review_conflict" {
			t.Fatal(err)
		}
		details, _ := failure.Details.(map[string]any)
		if details["reason"] != reason || details["current_revision"] != revision {
			t.Fatal(failure.Details)
		}
	}
	request := func(finding int64) FindingRouteRequest {
		return FindingRouteRequest{ExpectedRevision: adjudicationRevision(0), Finding: finding, Unassigned: true, Reason: "Belongs elsewhere"}
	}
	if _, err := f.e.CreateFindingRoute(t.Context(), writer, "route-first", id, request(0)); err != nil {
		t.Fatal(err)
	}
	_, err := f.e.CreateFindingRoute(t.Context(), writer, "route-second", id, request(1))
	stale(err, "adjudication_revision_conflict", 1)

	route := adjudicationRead(t, f, id).Findings[0].RouteID
	_, err = f.e.DecideFindingRoute(t.Context(), writer, "decide-stale", route, FindingRouteDecisionRequest{ExpectedRevision: adjudicationRevision(5), Disposition: "accepted", Reason: "Valid"})
	stale(err, "route_revision_conflict", 1)
}
