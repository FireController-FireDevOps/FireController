package reviews

import (
	"os"
	"testing"
)

func TestSubagentDecisionSeverityCorrection(t *testing.T) {
	f, token, base := subagentFixture(t)
	r := subagentRecord(t, f, token, base, "major", subagentInput())
	path := base + "/" + r.ID
	d := map[string]any{"finding": 0, "disposition": "deferred", "reason": "Handle later", "severity": "low"}
	body := map[string]any{"expected_revision": r.Revision, "decisions": []any{d}}
	if w := f.call("POST", path+"/updates", token, "no-reason", body); w.Code/100 == 2 {
		t.Fatal("lowered a major without a reason")
	}
	d["severity_reason"] = "Only changes a label"
	if w := f.call("POST", path+"/updates", token, "lower", body); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := subagentRead(t, f, token, path).Findings[0]; got.Severity != "low" || got.Disposition != "deferred" {
		t.Fatal(got)
	}
}

func TestDecisionSeveritySchemaUpgrade(t *testing.T) {
	f, token, base := subagentFixture(t)
	db := f.store.DB()
	check := func() {
		t.Helper()
		var version string
		if err := db.QueryRow("SELECT value FROM metadata WHERE key='schema:reviews'").Scan(&version); err != nil || version != "16" {
			t.Fatalf("reviews version %q: %v", version, err)
		}
	}
	check()
	r := subagentRecord(t, f, token, base, "pre-upgrade", subagentInput())
	// Recreate the populated v15 layout, including its existing pull text table.
	undo, err := os.ReadFile("testdata/undo_finding_severity.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(undo)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := EnsureSchema(t.Context(), f.store); err != nil {
			t.Fatal(err)
		}
	}
	check()
	if got := subagentRead(t, f, token, base+"/"+r.ID).Findings[0]; got.Severity != "high" {
		t.Fatal(got)
	}
	var correction, reason string
	if err := db.QueryRow("SELECT corrected_severity,severity_reason FROM review_finding_versions WHERE run_id=?", r.ID).Scan(&correction, &reason); err != nil || correction != "" || reason != "" {
		t.Fatal(correction, reason, err)
	}
}

func TestHostedOriginalSeverityAfterCorrection(t *testing.T) {
	var detail RunDetailResponse
	detail.Run.Channel = "hosted"
	detail.Findings = []FindingView{{Finding: Finding{Severity: "low", OriginalSeverity: "unknown", Detail: "_Major_"}}}
	addFindingDisplaySeverity(&detail)
	got := detail.Findings[0]
	if got.OriginalSeverity != "high" || got.Severity != "low" || got.DisplaySeverity != "" {
		t.Fatal(got)
	}
}
