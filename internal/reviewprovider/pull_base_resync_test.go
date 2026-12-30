package reviewprovider

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The resync reapplies the same base branch once per exact pair within the
// spacing, and the ancestry read decides containment from behind_by.
func TestResyncPullBaseWritesSameBaseOncePerPair(t *testing.T) {
	// This nonparallel fixture needs fresh ancestry and write history on every run.
	previous := pullBaseResyncs
	pullBaseResyncs = &pullBaseResyncMemo{contains: make(map[string]bool), written: make(map[string]time.Time)}
	t.Cleanup(func() { pullBaseResyncs = previous })
	head, parent := strings.Repeat("a", 40), strings.Repeat("c", 40)
	var patches []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/resync/compare/"+parent+"..."+head:
			_, _ = w.Write([]byte(`{"status":"ahead","behind_by":0,"ahead_by":3}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/owner/resync/compare/"):
			_, _ = w.Write([]byte(`{"status":"diverged","behind_by":2,"ahead_by":3}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/owner/resync/pulls/7":
			body, _ := io.ReadAll(r.Body)
			patches = append(patches, string(body))
			_, _ = w.Write([]byte(`{"title":"t","number":7,"state":"open","merged":false,"changed_files":4,"head":{"sha":"` + head + `","ref":"child","repo":{"id":5,"full_name":"owner/resync","default_branch":"main","private":false}},"base":{"sha":"` + parent + `","ref":"parent","repo":{"id":5,"full_name":"owner/resync","default_branch":"main","private":false}}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer s.Close()
	g := testGitHub(s, "synthetic-secret")
	if ok, err := g.ContainsCommit(t.Context(), "owner/resync", parent, head); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := g.ContainsCommit(t.Context(), "owner/resync", strings.Repeat("e", 40), head); err != nil || ok {
		t.Fatal(ok, err)
	}
	pull, written, err := g.ResyncPullBase(t.Context(), "owner/resync", 7, "parent", head, parent)
	if err != nil || !written || pull.BaseSHA != parent || pull.BaseRef != "parent" || len(patches) != 1 || patches[0] != `{"base":"parent"}` {
		t.Fatal(pull, written, err, patches)
	}
	if _, written, err := g.ResyncPullBase(t.Context(), "owner/resync", 7, "parent", head, parent); err != nil || written || len(patches) != 1 {
		t.Fatal("repeat pair wrote again", written, err, patches)
	}
}

// A workflow dispatch posts the ref and inputs and accepts GitHub's empty 204.
func TestDispatchWorkflowAcceptsNoContent(t *testing.T) {
	var bodies []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/repos/owner/repo/actions/workflows/contains-head.yml/dispatches" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		if len(bodies) > 1 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer s.Close()
	g := testGitHub(s, "synthetic-secret")
	if err := g.DispatchWorkflow(t.Context(), "owner/repo", "contains-head.yml", "develop", map[string]string{"pull": "7"}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || bodies[0] != `{"ref":"develop","inputs":{"pull":"7"}}` {
		t.Fatal(bodies)
	}
	if err := g.DispatchWorkflow(t.Context(), "owner/repo", "contains-head.yml", "develop", nil); err == nil {
		t.Fatal("a refused dispatch must fail")
	}
	if err := g.DispatchWorkflow(t.Context(), "owner/repo", "../x.yml", "develop", nil); err == nil || len(bodies) != 2 {
		t.Fatal("a path in the workflow name must be refused before any request", err)
	}
}

// The review-closed race reruns only the newest completed run of the exact
// head and base for that PR. GitHub shows run 15 with the PR's current base, but
// its name keeps the base it really ran on.
func TestRerunPullCIPicksTheExactCompletedRun(t *testing.T) {
	head, base, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	status := "completed"
	var reruns []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/actions/workflows/ci.yml/runs":
			if r.URL.Query().Get("head_sha") != head || r.URL.Query().Get("event") != "pull_request" {
				t.Errorf("query %s", r.URL.RawQuery)
			}
			_, _ = fmt.Fprintf(w, `{"total_count":5,"workflow_runs":[
{"id":11,"run_number":5,"status":"completed","event":"pull_request","head_sha":%[1]q,"pull_requests":[{"number":7,"base":{"sha":%[2]q}}]},
{"id":12,"run_number":6,"display_title":"CI pr-7 base-%[2]s head-%[1]s","status":%[4]q,"event":"pull_request","head_sha":%[1]q,"pull_requests":[{"number":7,"base":{"sha":%[2]q}}]},
{"id":13,"run_number":9,"status":"completed","event":"pull_request","head_sha":%[1]q,"pull_requests":[{"number":7,"base":{"sha":%[3]q}}]},
{"id":14,"run_number":8,"status":"completed","event":"pull_request","head_sha":%[1]q,"pull_requests":[{"number":8,"base":{"sha":%[2]q}}]},
{"id":15,"run_number":10,"display_title":"CI pr-7 base-%[3]s head-%[1]s","status":"completed","event":"pull_request","head_sha":%[1]q,"pull_requests":[{"number":7,"base":{"sha":%[2]q}}]}]}`, head, base, other, status)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/repos/owner/repo/actions/runs/"):
			reruns = append(reruns, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer s.Close()
	g := testGitHub(s, "synthetic-secret")
	started, err := g.RerunPullCI(t.Context(), "owner/repo", "ci.yml", 7, head, base)
	if err != nil || !started || len(reruns) != 1 || reruns[0] != "/repos/owner/repo/actions/runs/12/rerun" {
		t.Fatal(started, err, reruns)
	}
	status = "in_progress"
	if started, err := g.RerunPullCI(t.Context(), "owner/repo", "ci.yml", 7, head, base); err != nil || started || len(reruns) != 1 {
		t.Fatal("a run still going must not be rerun", started, err, reruns)
	}
	if _, err := g.RerunPullCI(t.Context(), "owner/repo", "../ci.yml", 7, head, base); err == nil || len(reruns) != 1 {
		t.Fatal("a path in the workflow name must be refused", err)
	}
}

func TestRerunPullCINoMatchingBase(t *testing.T) {
	head, base, old := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("reran an old comparison")
		}
		_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":1,"run_number":1,"display_title":"CI base-%s","status":"completed","event":"pull_request","head_sha":%q,"pull_requests":[{"number":7,"base":{"sha":%q}}]}]}`, old, head, base)
	}))
	defer s.Close()
	started, err := testGitHub(s, "").RerunPullCI(t.Context(), "owner/repo", "ci.yml", 7, head, base)
	if started || !errors.Is(err, ErrNoFullCIRun) {
		t.Fatalf("no matching run: %v, %v", started, err)
	}
}

func TestRerunPullCIRequiresBase(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("requested a run without a base") }))
	defer server.Close()
	g := testGitHub(server, "synthetic-secret")
	if started, err := g.RerunPullCI(t.Context(), "owner/repo", "ci.yml", 7, candidateHead, ""); err == nil || started {
		t.Fatal("empty base must never select a run", started, err)
	}
}

// Labels and commit statuses for full CI on review close.
func TestPullLabelsAndCommitStatusState(t *testing.T) {
	sha := strings.Repeat("a", 40)
	var seen []string
	labelMissing := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/7/labels":
			_, _ = w.Write([]byte(`[{"name":"full-ci"}]`))
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/7/labels/full ci":
			if labelMissing {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Label does not exist"}`))
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/commits/"+sha+"/statuses":
			if r.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", `<http://`+r.Host+r.URL.Path+`?per_page=100&page=2>; rel="next"`)
				_, _ = w.Write([]byte("[" + strings.Repeat(`{"state":"success","context":"Other"},`, 99) + `{"state":"pending","context":"Other"}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"state":"success","context":"Other"},{"state":"pending","context":"Full CI","description":"Quick checks only on merge x.","target_url":"https://github.com/owner/repo/actions/runs/11","created_at":"2026-02-03T12:15:00Z"},{"state":"failure","context":"Full CI"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/pulls/7":
			_, _ = w.Write([]byte(`{"state":"open","mergeable":true,"merge_commit_sha":"` + strings.Repeat("c", 40) + `"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/pulls/8":
			_, _ = w.Write([]byte(`{"state":"open","mergeable":null,"merge_commit_sha":"` + strings.Repeat("c", 40) + `"}`))
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer s.Close()
	g := testGitHub(s, "synthetic-secret")
	if merge, err := g.PullTestMerge(t.Context(), "owner/repo", 7); err != nil || merge != strings.Repeat("c", 40) {
		t.Fatal("current test merge", merge, err)
	}
	if merge, err := g.PullTestMerge(t.Context(), "owner/repo", 8); err != nil || merge != "" {
		t.Fatal("a merge GitHub has not computed is none", merge, err)
	}
	seen = nil
	if err := g.AddPullLabel(t.Context(), "owner/repo", 7, "full-ci"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(seen[0], `{"labels":["full-ci"]}`) {
		t.Fatalf("add body: %s", seen[0])
	}
	if err := g.RemovePullLabel(t.Context(), "owner/repo", 7, "full ci"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seen[1], "/labels/full%20ci") {
		t.Fatalf("label not escaped: %s", seen[1])
	}
	labelMissing = true
	if err := g.RemovePullLabel(t.Context(), "owner/repo", 7, "full ci"); err != nil {
		t.Fatal("a label the PR lacks is no error", err)
	}
	if status, err := g.LatestCommitStatus(t.Context(), "owner/repo", sha, "Full CI"); err != nil || status.State != "pending" || status.Description != "Quick checks only on merge x." || status.TargetURL == nil || *status.TargetURL != "https://github.com/owner/repo/actions/runs/11" || status.CreatedAt != "2026-02-03T12:15:00Z" {
		t.Fatal("newest Full CI status", status, err)
	}
	if status, err := g.LatestCommitStatus(t.Context(), "owner/repo", sha, "Missing"); err != nil || status.State != "" {
		t.Fatal("unset context", status, err)
	}
	if err := g.AddPullLabel(t.Context(), "owner/repo", 7, " bad"); err == nil {
		t.Fatal("padded label accepted")
	}
}

func TestNullableRunFieldsKeepOtherComparisons(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	match := fmt.Sprintf(`{"id":1,"run_number":2,"event":"pull_request","head_sha":%q,"status":"completed","pull_requests":[{"number":7,"base":{"sha":%q,"ref":"main"}}]}`, head, base)
	for _, field := range []string{`"status":null`, `"pull_requests":null`} {
		row := fmt.Sprintf(`{"id":2,"run_number":3,"event":"pull_request","head_sha":%q,%s}`, head, field)
		var page pullCIRunPage
		if err := decodeProviderJSON([]byte(`{"total_count":2,"workflow_runs":[`+row+","+match+"]}"), &page); err != nil {
			t.Errorf("%s blocked the page: %v", field, err)
			continue
		}
		if len(page.Runs) != 2 || page.Runs[0].matches(7, head, base, "main") ||
			!page.Runs[1].completed() || !page.Runs[1].matches(7, head, base, "main") || page.Runs[1].matches(7, head, base, "other") {
			t.Fatalf("wrong comparison for %s", field)
		}
	}
	var unknown pullCIRun
	data := strings.Replace(match, `"completed"`, "null", 1)
	if err := decodeProviderJSON([]byte(data), &unknown); err != nil || !unknown.matches(7, head, base, "main") || unknown.completed() {
		t.Fatalf("null status changed the comparison or proved completion: %v", err)
	}
	for _, bad := range []string{`{"status":false}`, `{"pull_requests":{}}`, `{"pull_requests":[null]}`, `{"pull_requests":[{"base":{"sha":null}}]}`, `{"id":null}`} {
		if decodeProviderJSON([]byte(bad), new(pullCIRun)) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestNullableCommitStatusDescription(t *testing.T) {
	for _, tc := range []struct {
		desc, want string
		bad        bool
	}{
		{"null", "", false}, {`"Quick checks"`, "Quick checks", false}, {"false", "", true},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Error(r.Method)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			fmt.Fprintf(w, `[{"context":"Other","state":"success","description":null},{"context":"Full CI","state":"pending","description":%s},{"context":"Full CI","state":"failure"}]`, tc.desc)
		}))
		g := testGitHub(s, "fixture")
		status, err := g.LatestCommitStatus(t.Context(), "owner/repo", strings.Repeat("c", 40), "Full CI")
		s.Close()
		if tc.bad {
			if err == nil {
				t.Error("accepted malformed description")
			}
			continue
		}
		if err != nil || status.Context != "Full CI" || status.State != "pending" || status.Description != tc.want || status.TestMerge() != "" {
			t.Errorf("description %s: %+v %v", tc.desc, status, err)
		}
	}
}

func TestLatestCommitStatusUsesNewestContextIgnoringCase(t *testing.T) {
	for _, state := range []string{"failure", "unexpected"} {
		t.Run(state, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected method %s", r.Method)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				fmt.Fprintf(w, `[{"context":"CI-extra","state":"success"},
					{"context":"CI","state":%q,"description":"new","target_url":"https://example.org/run/2","created_at":"2026-12-30T12:00:00Z"},
					{"context":"ci","state":"success","description":"old"}]`, state)
			}))
			defer s.Close()
			g := testGitHub(s, "fixture")
			got, err := g.LatestCommitStatus(t.Context(), "owner/repo", strings.Repeat("c", 40), "ci")
			if state == "unexpected" {
				var failure *Error
				if !errors.As(err, &failure) || failure.Code != "provider_invalid_response" || got != (CommitStatus{}) {
					t.Fatalf("invalid newest state: %+v %v", got, err)
				}
				return
			}
			if err != nil || got.State != state || got.Context != "CI" || got.Description != "new" ||
				got.TargetURL == nil || *got.TargetURL != "https://example.org/run/2" || got.CreatedAt != "2026-12-30T12:00:00Z" {
				t.Fatalf("wrong status: %+v %v", got, err)
			}
		})
	}
}
