package reviewprovider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
		case "/repos/owner/repo":
			answer(map[string]any{"id": 20, "full_name": "owner/repo", "default_branch": "develop"})
		case base + "workflows":
			answer(map[string]any{"total_count": 1, "workflows": []map[string]any{{"id": 11, "path": ".github/workflows/scan.yml", "state": "active"}}})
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

func TestScheduleSettledExplicitWorkflowLifecycle(t *testing.T) {
	for _, state := range []string{"deleted", "disabled_fork", "disabled_inactivity", "disabled_manually", "", "unknown", "disabled", "Active"} {
		t.Run(state, func(t *testing.T) {
			var workflows, repos atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/owner/repo/actions/workflows/nightly.yml":
					workflows.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"state": state})
				case "/repos/owner/repo":
					repos.Add(1)
					if r.Header.Get("If-None-Match") != "" {
						t.Error("identity was conditional")
					}
					w.Header().Set("ETag", `"identity"`)
					_, _ = w.Write([]byte(`{"id":20,"full_name":"owner/repo","default_branch":"develop"}`))
				default:
					t.Error("unexpected call", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			want := state == "deleted" || state == "disabled_fork" || state == "disabled_inactivity" || state == "disabled_manually"
			g := testGitHub(server, "token")
			for range 2 {
				settled, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, "develop", "nightly.yml", time.Now())
				if settled != want || (want && err != nil) || (!want && !hasCode(err, "provider_invalid_response")) {
					t.Fatalf("state %q: settled=%t err=%v", state, settled, err)
				}
			}
			wantRepos := int64(0)
			if want {
				wantRepos = 2
			}
			if workflows.Load() != 2 || repos.Load() != wantRepos {
				t.Fatalf("unexpected reads: workflows=%d repositories=%d", workflows.Load(), repos.Load())
			}
		})
	}
}

func TestScheduleSettledDisabledWorkflowRejectsReplacementOrUnavailableRepository(t *testing.T) {
	for _, state := range []string{"deleted", "disabled_manually"} {
		for _, tc := range []struct {
			name, body string
			status     int
		}{
			{"recreated", `{"id":21,"full_name":"owner/repo","default_branch":"develop"}`, 200},
			{"wrong-name", `{"id":20,"full_name":"owner/other","default_branch":"develop"}`, 200},
			{"not-found", `{}`, 404},
			{"unavailable", `{}`, 503},
		} {
			t.Run(state+"/"+tc.name, func(t *testing.T) {
				var calls atomic.Int64
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					switch r.URL.Path {
					case "/repos/owner/repo/actions/workflows/nightly.yml":
						_ = json.NewEncoder(w).Encode(map[string]any{"state": state})
					case "/repos/owner/repo":
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte(tc.body))
					default:
						t.Error("unexpected read", r.URL)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				settled, err := testGitHub(server, "token").ScheduleSettled(t.Context(), "owner/repo", 20, "develop", "nightly.yml", time.Now())
				if settled || calls.Load() != 2 {
					t.Fatalf("unbound terminal state accepted: settled=%t calls=%d err=%v", settled, calls.Load(), err)
				}
				if tc.status == 200 {
					if !hasCode(err, "provider_invalid_response") {
						t.Fatalf("identity mismatch error lost: %v", err)
					}
				} else if failure, ok := err.(*Error); !ok || failure.Status != tc.status {
					t.Fatalf("provider error lost: %v", err)
				}
			})
		}
	}
}

func TestScheduleSettledMissingWorkflowRequiresLiveAccess(t *testing.T) {
	const identity = `{"id":20,"full_name":"owner/repo","default_branch":"develop"}`
	const other = `{"id":21,"full_name":"owner/repo","default_branch":"develop"}`
	const list = `{"total_count":2,"workflows":[{"id":1,"path":".github/workflows/other.yml","state":"active"}]}`
	for _, tc := range []struct {
		name       string
		repoStatus int
		repoBody   string
		listStatus int
		listBody   string
		want       bool
		listCalls  int64
	}{
		{"accessible", 200, identity, 200, list, true, 2},
		{"empty-accessible", 200, identity, 200, `{"total_count":0,"workflows":[]}`, true, 2},
		{"repository-404", 404, `{}`, 200, list, false, 0},
		{"wrong-repository", 200, other, 200, list, false, 0},
		{"actions-404", 200, identity, 404, `{}`, false, 2},
		{"actions-403", 200, identity, 403, `{}`, false, 2},
		{"malformed-list", 200, identity, 200, `{"total_count":2,"workflows":[]}`, false, 2},
		{"malformed-row", 200, identity, 200, `{"total_count":1,"workflows":[{"id":1,"path":".github/workflows/other.yml","state":"unknown"}]}`, false, 2},
		{"contradictory-row", 200, identity, 200, `{"total_count":1,"workflows":[{"id":1,"path":".github/workflows/nightly.yml","state":"active"}]}`, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var repos, lists, workflows atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/repos/owner/repo/actions/workflows/nightly.yml" {
					workflows.Add(1)
					http.NotFound(w, r)
					return
				}
				if r.Header.Get("If-None-Match") != "" {
					t.Error("cached permission witness", r.URL)
				}
				w.Header().Set("ETag", `"witness"`)
				switch r.URL.Path {
				case "/repos/owner/repo":
					repos.Add(1)
					w.WriteHeader(tc.repoStatus)
					_, _ = w.Write([]byte(tc.repoBody))
				case "/repos/owner/repo/actions/workflows":
					lists.Add(1)
					if r.URL.Query().Get("per_page") != "1" {
						t.Error("unbounded permission witness", r.URL)
					}
					w.WriteHeader(tc.listStatus)
					_, _ = w.Write([]byte(tc.listBody))
				default:
					t.Error("unexpected request", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			g := testGitHub(server, "token")
			for range 2 {
				settled, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, "develop", "nightly.yml", time.Now())
				if settled != tc.want || (err == nil) != tc.want {
					t.Fatalf("settled=%t err=%v want %t", settled, err, tc.want)
				}
				if tc.repoStatus != 200 || tc.listStatus != 200 && tc.listCalls != 0 {
					if failure, ok := err.(*Error); !ok || failure.Status != max(tc.repoStatus, tc.listStatus) {
						t.Fatalf("witness error lost: %v", err)
					}
				}
			}
			if repos.Load() != 2 || workflows.Load() != 2 || lists.Load() != tc.listCalls {
				t.Fatalf("wrong witness calls: repo %d workflow %d list %d", repos.Load(), workflows.Load(), lists.Load())
			}
		})
	}
}

func TestScheduledEmptyRunsRequireFreshRepositoryIdentity(t *testing.T) {
	for _, manual := range []bool{false, true} {
		for _, tc := range []struct {
			name, body string
			status     int
			ok         bool
		}{
			{"matching", `{"id":20,"full_name":"owner/repo","default_branch":"develop"}`, 200, true},
			{"replacement", `{"id":21,"full_name":"owner/repo","default_branch":"develop"}`, 200, false},
			{"wrong-name", `{"id":20,"full_name":"owner/other","default_branch":"develop"}`, 200, false},
			{"inaccessible", `{}`, 404, false},
		} {
			t.Run(map[bool]string{false: "scheduled", true: "manual"}[manual]+"/"+tc.name, func(t *testing.T) {
				var repos, runs, workflows atomic.Int64
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/repos/owner/repo":
						repos.Add(1)
						if r.Header.Get("If-None-Match") != "" {
							t.Error("identity was conditional")
						}
						w.Header().Set("ETag", `"identity"`)
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte(tc.body))
					case "/repos/owner/repo/actions/workflows/nightly.yml":
						workflows.Add(1)
						_, _ = w.Write([]byte(`{"state":"active"}`))
					case "/repos/owner/repo/actions/runs", "/repos/owner/repo/actions/workflows/nightly.yml/runs":
						runs.Add(1)
						_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
					default:
						t.Error("unexpected read", r.URL)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				g := testGitHub(server, "token")
				for range 2 {
					var err error
					if manual {
						var settled bool
						settled, err = g.ScheduleSettled(t.Context(), "owner/repo", 20, "develop", "nightly.yml", time.Now())
						if settled {
							t.Fatal("empty manual runs settled failure")
						}
					} else {
						var page ScheduledRunPage
						page, err = g.ScheduledRuns(t.Context(), "owner/repo", 20, "develop")
						if page.Complete != tc.ok || len(page.Runs) != 0 {
							t.Fatalf("empty page complete=%t want %t", page.Complete, tc.ok)
						}
					}
					if (err == nil) != tc.ok {
						t.Fatalf("identity mismatch not preserved: %v", err)
					}
					if !tc.ok && tc.status == 200 && !hasCode(err, "provider_invalid_response") {
						t.Fatalf("identity error: %v", err)
					}
					if tc.status == 404 {
						if failure, ok := err.(*Error); !ok || failure.Status != 404 {
							t.Fatalf("provider error: %v", err)
						}
					}
				}
				wantWorkflows := int64(0)
				if manual {
					wantWorkflows = 2
				}
				if repos.Load() != 2 || runs.Load() != 2 || workflows.Load() != wantWorkflows {
					t.Fatalf("reads repo=%d runs=%d workflows=%d", repos.Load(), runs.Load(), workflows.Load())
				}
			})
		}
	}
}

func TestScheduledRunsLongWorkflowAndUnknownRows(t *testing.T) {
	const base = "/repos/owner/repo/actions/"
	const branch = "develop"
	longFile := strings.Repeat("a", 97) + ".yml"   // 101 bytes, beyond the old cap.
	maxFile := strings.Repeat("é", 125) + "a.yaml" // 256 bytes, over the bound.
	maxValid := strings.Repeat("é", 125) + ".yaml" // 255 UTF-8 bytes.
	failed := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	row := func(path, event, conclusion string, at time.Time) map[string]any {
		return map[string]any{"run_number": 7, "path": path, "head_branch": branch, "event": event, "status": "completed", "conclusion": conclusion, "created_at": at.Format(time.RFC3339), "html_url": "https://github.example/run", "repository": map[string]any{"id": 20}}
	}
	for _, tc := range []struct {
		name, extra string
		complete    bool
	}{
		{"all-supported", "", true},
		{"too-long", workflowDirectory + maxFile, false},
		{"ambiguous-or-malformed", workflowDirectory + "sub/unsafe.yml", false},
		{"non-file", "dynamic/other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case base + "runs":
					rows := []map[string]any{row(workflowDirectory+longFile+"@refs/heads/"+branch, "schedule", "failure", failed), row(workflowDirectory+maxValid, "schedule", "failure", failed)}
					if tc.extra != "" {
						rows = append(rows, row(tc.extra, "schedule", "failure", failed))
					}
					_ = json.NewEncoder(w).Encode(headRunEnvelope(rows, len(rows)))
				case base + "workflows/" + longFile:
					_ = json.NewEncoder(w).Encode(map[string]any{"state": "active"})
				case base + "workflows/" + longFile + "/runs":
					_ = json.NewEncoder(w).Encode(headRunEnvelope([]map[string]any{row(workflowDirectory+longFile, "workflow_dispatch", "success", failed.Add(time.Hour))}, 1))
				default:
					t.Error("unexpected path", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			g := testGitHub(server, "token")
			page, err := g.ScheduledRuns(t.Context(), "owner/repo", 20, branch)
			if err != nil || page.Complete != tc.complete || len(page.Runs) != 2 || page.Runs[0].File != longFile || page.Runs[1].File != maxValid {
				t.Fatalf("page=%+v err=%v", page, err)
			}
			if settled, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, branch, longFile, failed); err != nil || !settled {
				t.Fatalf("long workflow settlement=%t err=%v", settled, err)
			}
			if settled, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, branch, maxFile, failed); settled || !hasCode(err, "provider_invalid_response") {
				t.Fatalf("unsupported selector=%t err=%v", settled, err)
			}
		})
	}
}

func TestScheduledEntryPointsUnavailableAdapter(t *testing.T) {
	for name, g := range map[string]*GitHub{
		"nil":       nil,
		"empty":     {},
		"no_client": {baseURL: "https://github.example"},
		"bad_base":  {httpClient: &http.Client{}},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			page, err := g.ScheduledRuns(t.Context(), "owner/repo", 20, "develop")
			if !hasCode(err, "provider_unavailable") || page.Complete || len(page.Runs) != 0 {
				t.Fatal("unavailable scheduled runs", page, err)
			}
			settled, err := g.ScheduleSettled(t.Context(), "owner/repo", 20, "develop", "scan.yml", now)
			if !hasCode(err, "provider_unavailable") || settled {
				t.Fatal("unavailable schedule settlement", settled, err)
			}
			_, err = g.ScheduledRuns(t.Context(), "owner/repo", 0, "develop")
			if !hasCode(err, "provider_invalid_response") {
				t.Fatal("adapter availability masked invalid scheduled selector", err)
			}
			_, err = g.ScheduleSettled(t.Context(), "owner/repo", 20, "develop", "../scan.yml", now)
			if !hasCode(err, "provider_invalid_response") {
				t.Fatal("adapter availability masked invalid workflow selector", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err = g.ScheduledRuns(ctx, "owner/repo", 20, "develop")
			if !errors.Is(err, context.Canceled) || !hasCode(err, "provider_unavailable") {
				t.Fatal("adapter availability masked scheduled cancellation", err)
			}
			_, err = g.ScheduleSettled(ctx, "owner/repo", 20, "develop", "scan.yml", now)
			if !errors.Is(err, context.Canceled) || !hasCode(err, "provider_unavailable") {
				t.Fatal("adapter availability masked settlement cancellation", err)
			}
		})
	}
}
