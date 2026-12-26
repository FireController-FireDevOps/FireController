package reviewprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestScheduledRunsAndSettledWorkflows(t *testing.T) {
	failed := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	row := func(event, path string, at time.Time) map[string]any {
		return map[string]any{"run_number": 7, "name": "Weekly scan", "path": path, "head_branch": "develop", "event": event, "status": "completed",
			"conclusion": "failure", "created_at": at.Format(time.RFC3339), "html_url": "https://github.example/run", "repository": map[string]any{"id": 20}}
	}
	passedRow := func(event, path string, at time.Time) map[string]any {
		out := row(event, path, at)
		out["conclusion"] = "success"
		return out
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		q, base := r.URL.Query(), "/repos/owner/repo/actions/"
		switch r.URL.Path {
		case base + "runs":
			if q.Get("event") != "schedule" || q.Get("branch") != "develop" || q.Get("per_page") != "100" {
				t.Error("unselected scheduled runs", r.URL)
			}
			answer(headRunEnvelope([]map[string]any{
				passedRow("schedule", ".github/workflows/passed.yml@refs/heads/develop", failed.Add(time.Hour)),
				row("schedule", ".github/workflows/scan.yml@refs/heads/develop", failed),
				row("schedule", "dynamic/other", failed),
			}, 4))
		case base + "workflows/off.yml":
			answer(map[string]any{"state": "disabled_manually"})
		case base + "workflows/scan.yml", base + "workflows/fixed.yml", base + "workflows/failed.yml", base + "workflows/queued.yml":
			answer(map[string]any{"state": "active"})
		case base + "workflows/scan.yml/runs":
			answer(headRunEnvelope([]map[string]any{passedRow("workflow_dispatch", ".github/workflows/scan.yml", failed.Add(-time.Hour))}, 1))
		case base + "workflows/fixed.yml/runs":
			if q.Get("event") != "workflow_dispatch" || q.Get("status") != "success" || q.Get("branch") != "develop" {
				t.Error("unselected manual pass", r.URL)
			}
			answer(headRunEnvelope([]map[string]any{passedRow("workflow_dispatch", ".github/workflows/fixed.yml", failed.Add(time.Hour))}, 1))
		case base + "workflows/failed.yml/runs", base + "workflows/queued.yml/runs":
			if q.Get("event") != "workflow_dispatch" || q.Get("status") != "success" || q.Get("branch") != "develop" {
				t.Error("unselected manual pass", r.URL)
			}
			// The provider returned a newer nonsuccess despite the success
			// filter. Neither completed failure nor queued work settles it.
			out := row("workflow_dispatch", ".github/workflows/failed.yml", failed.Add(time.Hour))
			if r.URL.Path == base+"workflows/queued.yml/runs" {
				out["path"] = ".github/workflows/queued.yml"
				out["status"], out["conclusion"] = "queued", nil
			}
			answer(headRunEnvelope([]map[string]any{out}, 1))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	g := testGitHub(server, "synthetic-token")
	page, err := g.ScheduledRuns(t.Context(), "owner/repo", 20, "develop")
	if err != nil || page.Complete || len(page.Runs) != 2 ||
		page.Runs[0].File != "passed.yml" || page.Runs[0].Conclusion != "success" || !page.Runs[0].CreatedAt.Equal(failed.Add(time.Hour)) ||
		page.Runs[1].File != "scan.yml" || page.Runs[1].Conclusion != "failure" || !page.Runs[1].CreatedAt.Equal(failed) {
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
	for _, file := range []string{"failed.yml", "queued.yml"} {
		got, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, "develop", file, failed)
		if failure, ok := err.(*Error); got || !ok || failure.Code != "provider_invalid_response" {
			t.Errorf("non-success result settled %s: got=%t err=%v", file, got, err)
		}
	}
}

func TestScheduledWorkflowFilePreservesSpacesAndAtSigns(t *testing.T) {
	for _, tc := range []struct{ path, branch, want string }{
		{".github/workflows/nightly backup.yml", "main", "nightly backup.yml"},
		{".github/workflows/nightly@backup.yaml", "main", "nightly@backup.yaml"},
		{".github/workflows/nightly @ backup.yaml@refs/heads/release/night@blue", "release/night@blue", "nightly @ backup.yaml"},
		{".github/workflows/nightly@backup.yml@develop", "develop", "nightly@backup.yml"},
		{".github/workflows/nightly.yml@refs/heads/other", "main", ""},
		{".github/workflows/nightly.yml@other", "main", ""},
		{".github/workflows/nightly.yml@branch.yml", "branch.yml", ""},
		{".github/workflows/nightly.yml@refs/heads/branch.yml", "branch.yml", "nightly.yml"},
		{".github/workflows/sub/nightly.yml", "main", ""},
		{".github/workflows/../nightly.yml", "main", ""},
		{".github/workflows/nightly%2fbackup.yml", "main", ""},
		{".github/workflows/nightly?backup.yml", "main", ""},
		{".github/workflows/nightly#backup.yml", "main", ""},
		{".github/workflows/nightly\\backup.yml", "main", ""},
		{".github/workflows/nightly\tbackup.yml", "main", ""},
		{"other/workflows/nightly.yml", "main", ""},
	} {
		got, ok := scheduledWorkflowFile(tc.path, tc.branch)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%q branch %q: got %q/%t, want %q", tc.path, tc.branch, got, ok, tc.want)
		}
	}
}

func TestScheduledWorkflowSettlementUsesExactEscapedFilename(t *testing.T) {
	const file = "nightly @ backup.yaml"
	const branch = "release/night@blue"
	const base = "/repos/owner/repo/actions/"
	failed := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	var wrongFile atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row := func(event, path string, at time.Time, conclusion string) map[string]any {
			return map[string]any{"run_number": 7, "path": path, "head_branch": branch, "event": event, "status": "completed",
				"conclusion": conclusion, "created_at": at.Format(time.RFC3339), "html_url": "https://github.example/run", "repository": map[string]any{"id": 20}}
		}
		path := workflowDirectory + file + "@refs/heads/" + branch
		switch r.URL.Path {
		case base + "runs":
			_ = json.NewEncoder(w).Encode(headRunEnvelope([]map[string]any{row("schedule", path, failed, "failure")}, 1))
		case base + "workflows/" + file:
			if r.URL.EscapedPath() != base+"workflows/"+url.PathEscape(file) {
				t.Error("workflow filename was not escaped exactly", r.URL.EscapedPath())
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "active"})
		case base + "workflows/" + file + "/runs":
			if r.URL.EscapedPath() != base+"workflows/"+url.PathEscape(file)+"/runs" || r.URL.Query().Get("branch") != branch {
				t.Error("manual workflow was not selected exactly", r.URL)
			}
			if wrongFile.Load() {
				path = workflowDirectory + "other.yml@refs/heads/" + branch
			}
			_ = json.NewEncoder(w).Encode(headRunEnvelope([]map[string]any{row("workflow_dispatch", path, failed.Add(time.Hour), "success")}, 1))
		default:
			t.Errorf("unexpected request: %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	g := testGitHub(server, "synthetic-token")
	page, err := g.ScheduledRuns(t.Context(), "owner/repo", 20, branch)
	if err != nil || len(page.Runs) != 1 || page.Runs[0].File != file || page.Runs[0].Name != file {
		t.Fatalf("scheduled path lost filename: %+v %v", page, err)
	}
	if settled, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, branch, file, failed); err != nil || !settled {
		t.Fatalf("matching later success did not settle: %t %v", settled, err)
	}
	wrongFile.Store(true)
	if settled, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, branch, file, failed); settled || !hasCode(err, "provider_invalid_response") {
		t.Fatalf("another workflow's success settled the selected one: %t %v", settled, err)
	}
	for _, invalid := range []string{"../scan.yml", "sub/scan.yml", "scan%2fother.yml", "scan?other.yml", "scan#other.yml", "scan\\other.yml", "scan\tother.yml"} {
		if settled, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, branch, invalid, failed); settled || !hasCode(err, "provider_invalid_response") {
			t.Fatalf("invalid filename %q accepted: %t %v", invalid, settled, err)
		}
	}
}
