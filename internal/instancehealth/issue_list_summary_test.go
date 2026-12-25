package instancehealth_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestHealthIssueListShowsCompleteOpenSummary(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home + "/health"
	settings := map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator}}
	if w := f.do(http.MethodPut, base+"/settings", f.admin, "", settings); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, issue := range []struct {
		subject, severity, state, at, resolved string
	}{
		{"older critical", "critical", "open", "2026-12-01T00:00:00Z", ""},
		{"newer warning", "warning", "open", "2026-12-02T00:00:00Z", ""},
		{"earlier resolved", "critical", "resolved", "2026-11-30T00:00:00Z", "2026-12-01T00:00:00Z"},
	} {
		_, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO instance_health_issues
 (id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 VALUES (?,'disk_low',?,?,?,?,?,1,'Volume usage observed',?,'','',0,'','','')`,
			core.NewID("health_issue"), issue.subject, issue.severity, issue.state, issue.at, issue.at, issue.resolved)
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func(query string) instancehealth.IssueList {
		t.Helper()
		w := f.do(http.MethodGet, base+"/issues?"+query, f.admin, "", nil)
		var out instancehealth.IssueList
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		if !out.Visible || !out.OperatorsConfigured || out.OpenCount != 2 || out.OpenCriticalCount != 1 {
			t.Fatalf("incorrect authorized summary: %+v", out)
		}
		return out
	}
	if out := read("limit=1"); len(out.Issues) != 1 || out.Issues[0].Severity != "critical" {
		t.Fatalf("old critical issue lost from open list: %+v", out)
	}
	if out := read("state=all&limit=3"); len(out.Issues) != 3 || out.Issues[0].State != "resolved" || out.Issues[1].Subject != "newer warning" || out.Issues[2].Subject != "older critical" {
		t.Fatalf("all view did not retain resolved-first history and open recency order: %+v", out)
	}
	reader := "synthetic-summary-home-reader"
	f.grant(f.home, reader, "read")
	w := f.do(http.MethodGet, base+"/issues", reader, "", nil)
	var hidden instancehealth.IssueList
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &hidden) != nil {
		t.Fatal("hidden health summary request failed", w.Code)
	}
	if hidden.Visible || len(hidden.Issues) != 0 || hidden.OperationsHomeProjectID != "" ||
		hidden.OpenCount != 0 || hidden.OpenCriticalCount != 0 || hidden.OperatorsConfigured {
		t.Fatal("hidden health summary exposes instance status")
	}
}
