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
	req := FindingDecisionRequest{ExpectedRevision: adjudicationRevision(0), Disposition: "accepted", Reason: "Fix label", Severity: "medium"}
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

func TestRouteDecisionSeverityCountsAndHistory(t *testing.T) {
	f, _, ev, _ := routeProjectionFixture(t, true)
	before := routeProjectionRead(t, f, ev.ID).Findings[0]
	r := createProjectionRoute(t, f, ev.ID, "route-for-severity", 0, 0)
	scope := f.scope(t, attemptProject, f.writer, false)
	for i, level := range []string{"high", "low"} {
		d := FindingRouteDecisionRequest{ExpectedRevision: adjudicationRevision(int64(i + 1)), Disposition: "accepted", Reason: "Fix label", Severity: level, SeverityReason: "This label appears only in documentation"}
		if _, err := f.e.DecideFindingRoute(t.Context(), scope, "route-"+level, r.ID, d); err != nil {
			t.Fatal(err)
		}
		current := adjudicationRead(t, f, ev.ID).Findings[0]
		if current.Severity != level || current.OriginalSeverity != before.Severity || current.SeverityReason != d.SeverityReason {
			t.Fatal(current)
		}
		counts := routedViewGet(t, f, "?pull_number=2").Counts
		if counts.Open != 1 || counts.OpenMajor != int64(1-i) {
			t.Fatal(level, counts)
		}
		got := routeProjectionRead(t, f, ev.ID).Findings[0]
		if got.Severity != level || got.OriginalSeverity != before.Severity || got.SeverityReason != d.SeverityReason {
			t.Fatal(got)
		}
	}
}
