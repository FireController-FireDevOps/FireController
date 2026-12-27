package reviewexec

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecisionSeverityCorrection(t *testing.T) {
	f, _, id := adjudicationFixture(t, 2, false)
	scope := f.scope(t, attemptProject, f.writer, false)
	var req FindingDecisionRequest
	if err := json.Unmarshal([]byte(`{"expected_revision":0,"finding":0,"disposition":"deferred","reason":"Handle in follow-up","severity":"low","severity_reason":"Only a cosmetic label, no data loss"}`), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.DecideReviewFinding(t.Context(), scope, "lower-major", id, req); err != nil {
		t.Fatal(err)
	}
	var batch FindingDecisionBatchRequest
	if err := json.Unmarshal([]byte(`{"expected_revision":1,"items":[{"finding":0,"disposition":"accepted","reason":"Fix now"},{"finding":1,"disposition":"accepted","reason":"Loses data","severity":"high"}]}`), &batch); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.DecideReviewFindings(t.Context(), scope, "raise-minor", id, batch); err != nil {
		t.Fatal(err)
	}
	state := adjudicationRead(t, f, id)
	if !strings.Contains(encoded(state.Findings[0]), `"severity":"low"`) || !strings.Contains(encoded(state.Findings[0]), "Only a cosmetic label") || !strings.Contains(encoded(state.Findings[1]), `"severity":"high"`) {
		t.Fatal(state)
	}
}

func TestRouteDecisionSeverityCorrection(t *testing.T) {
	f, _, id := routeFixture(t, 1)
	route := routeCreate(t, f, id, "route-major", routeRequest(0, 0, 4))
	var req FindingRouteDecisionRequest
	if err := json.Unmarshal([]byte(`{"expected_revision":1,"disposition":"deferred","reason":"Handle later","severity":"low","severity_reason":"Only affects example text"}`), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.DecideFindingRoute(t.Context(), f.scope(t, attemptProject, f.writer, false), "lower-route", route.ID, req); err != nil {
		t.Fatal(err)
	}
	if got := routeRead(t, f, route.ID); !strings.Contains(encoded(got.Route), "Only affects example text") {
		t.Fatal(got.Route)
	}
}
