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

func TestDecisionSeverityGuardsAndFreeze(t *testing.T) {
	f, a, id := adjudicationFixture(t, 1, false)
	scope := f.scope(t, attemptProject, f.writer, false)
	req := FindingDecisionRequest{ExpectedRevision: adjudicationRevision(0), Disposition: "accepted", Reason: "Fix label", Severity: "low"}
	for _, reason := range []string{"", "Fix label", "  "} {
		req.SeverityReason = reason
		if _, err := f.e.DecideReviewFinding(t.Context(), scope, "no-explanation", id, req); err == nil {
			t.Fatal("allowed major downgrade without separate reason")
		}
	}
	req.SeverityReason = "Only a label on a settings screen"
	if _, err := f.e.DecideReviewFinding(t.Context(), scope, "lower", id, req); err != nil {
		t.Fatal(err)
	}
	adjudicationComplete(t, f, a)
	first := adjudicationRead(t, f, id)
	if first.FrozenAcceptedSeverity == nil || first.FrozenAcceptedSeverity.Minor != 1 {
		t.Fatal(first)
	}
	req.ExpectedRevision = adjudicationRevision(first.Revision)
	req.Severity = "high"
	req.SeverityReason = ""
	if _, err := f.e.DecideReviewFinding(t.Context(), scope, "raise", id, req); err != nil {
		t.Fatal(err)
	}
	now := adjudicationRead(t, f, id)
	if now.Findings[0].Severity != "high" || *now.FrozenAcceptedSeverity != *first.FrozenAcceptedSeverity {
		t.Fatal(now)
	}
}
