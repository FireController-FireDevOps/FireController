package reviewprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestScheduledRunsAndSettledWorkflows(t *testing.T) {
	failed := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	row := func(event, path string, at time.Time) map[string]any {
		return map[string]any{"run_number": 7, "name": "Weekly scan", "path": path, "head_branch": "develop", "event": event, "status": "completed",
			"conclusion": "failure", "created_at": at.Format(time.RFC3339), "html_url": "https://github.example/run", "repository": map[string]any{"id": 20}}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		q, base := r.URL.Query(), "/repos/owner/repo/actions/"
		switch r.URL.Path {
		case base + "runs":
			if q.Get("event") != "schedule" || q.Get("branch") != "develop" || q.Get("per_page") != "100" {
				t.Error("unselected scheduled runs", r.URL)
			}
			answer(headRunEnvelope([]map[string]any{row("schedule", ".github/workflows/scan.yml@refs/heads/develop", failed), row("schedule", "dynamic/other", failed)}, 3))
		case base + "workflows/off.yml":
			answer(map[string]any{"state": "disabled_manually"})
		case base + "workflows/scan.yml", base + "workflows/fixed.yml":
			answer(map[string]any{"state": "active"})
		case base + "workflows/scan.yml/runs":
			answer(headRunEnvelope([]map[string]any{row("workflow_dispatch", ".github/workflows/scan.yml", failed.Add(-time.Hour))}, 1))
		case base + "workflows/fixed.yml/runs":
			if q.Get("event") != "workflow_dispatch" || q.Get("status") != "success" || q.Get("branch") != "develop" {
				t.Error("unselected manual pass", r.URL)
			}
			answer(headRunEnvelope([]map[string]any{row("workflow_dispatch", ".github/workflows/fixed.yml", failed.Add(time.Hour))}, 1))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	g := testGitHub(server, "synthetic-token")
	page, err := g.ScheduledRuns(t.Context(), "owner/repo", 20, "develop")
	if err != nil || page.Complete || len(page.Runs) != 1 || page.Runs[0].File != "scan.yml" || page.Runs[0].Conclusion != "failure" || !page.Runs[0].CreatedAt.Equal(failed) {
		t.Fatal("scheduled page", page, err)
	}
	if _, err = g.ScheduledRuns(t.Context(), "owner/repo", 21, "develop"); err == nil {
		t.Fatal("another repository's runs accepted")
	}
	for file, want := range map[string]bool{"scan.yml": false, "fixed.yml": true, "off.yml": true, "deleted.yml": true} {
		if got, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, "develop", file, failed); err != nil || got != want {
			t.Error(file, got, err)
		}
	}
}
