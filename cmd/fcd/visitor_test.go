package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/clientbundle"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicture"
	"github.com/FireController-FireDevOps/FireController/internal/permissions"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/search"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

const (
	visitorProject = "project_00000000000000000000000000000001"
	visitorAgent   = "worker_00000000000000000000000000000001"
	visitorIdle    = "worker_00000000000000000000000000000002"
	visitorBusy    = "worker_00000000000000000000000000000003"
)

func visitorJob(n int) string { return fmt.Sprintf("job_%032x", n) }

type visitorFixture struct {
	t          *testing.T
	mux        *apiroutes.Recorder
	store      *core.Store
	admin      string
	publicRepo bool
	revision   int
	runs       map[string]string
	file       string
}

// newVisitorFixture fills a project through the real routes. Everything a
// visitor must never read says PRIVATE.
func newVisitorFixture(t *testing.T) *visitorFixture {
	t.Helper()
	ctx, dir := t.Context(), filepath.Join(t.TempDir(), "private")
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := ensureDaemonSchemas(ctx, store); err != nil {
		t.Fatal(err)
	}
	secret, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	execution, err := reviewexec.New(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &visitorFixture{t: t, store: store, admin: strings.TrimSpace(string(secret)), publicRepo: true, runs: map[string]string{}}
	resolver := publicRepository(func(context.Context, string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 41, FullName: "open/source", Public: f.publicRepo}, nil
	})
	f.mux = newDaemonRoutes(ctx, store, execution, nil, nil, nil, &clientbundle.Catalog{}, search.New(store, t.TempDir()), pagepicture.Config{}, func(string, int64) *projectmap.Pulls {
		return &projectmap.Pulls{Open: 6, Merged: 3310, MergedMonth: 131, Weeks: []projectmap.PullWeek{{Monday: "2026-12-21", Merged: 54}}, CountedAt: "2026-12-25T00:00:00Z"}
	}, resolver)
	f.sql(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES(?,'PRIVATE project name',41,'open/source')`, visitorProject)
	for id, name := range map[string]string{visitorAgent: "Dot", visitorIdle: "PRIVATE idle worker", visitorBusy: "Busy"} {
		f.sql(`INSERT INTO workers(project_id,id,name) VALUES(?,?,?)`, visitorProject, id, name)
	}
	f.sql(`INSERT INTO project_roles(project_id,role,worker_id,revision,actor_id,updated_at) VALUES(?,'coordinator',?,1,'PRIVATE_actor','2026-12-20T00:00:00Z')`, visitorProject, visitorAgent)
	f.sql(`INSERT INTO worker_role_briefs(project_id,worker_id,revision,body,updated_at,actor_id,actor_worker_id) VALUES(?,?,1,'PRIVATE instructions','2026-12-20T00:00:00Z','PRIVATE_actor','PRIVATE_worker')`, visitorProject, visitorAgent)
	for i, job := range []struct{ title, status, worker string }{
		{"Shown active job", "active", visitorBusy}, {"Shown blocked job", "blocked", visitorAgent}, {"PRIVATE parked job", "parked", visitorAgent},
		{"Finished job", "completed", visitorAgent}, {"PRIVATE hidden job", "active", visitorIdle},
	} {
		id := visitorJob(i + 1)
		f.sql(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at) VALUES(?,?,?,'PRIVATE brief',?,?,1,'2026-12-20T00:00:00Z','2026-12-20T00:00:00Z')`, visitorProject, id, job.title, job.worker, job.status)
		if i != 4 {
			f.show(id)
		}
		f.sql(`INSERT INTO job_progress(project_id,job_id,job_revision,summary,next,blocker,evidence_json) VALUES(?,?,1,'PRIVATE progress','PRIVATE next','PRIVATE blocker','[]')`, visitorProject, id)
		if i == 0 || i == 4 {
			body := "Shown note"
			if i == 4 {
				body = "PRIVATE note"
			}
			f.sql(`INSERT INTO job_summaries(project_id,job_id,revision,job_revision,title,body,actor_id,worker_id,created_at) VALUES(?,?,1,1,?,?,'PRIVATE_actor','','2026-12-20T00:00:00Z')`, visitorProject, id, job.title, body)
			f.sql(`INSERT INTO job_change_entries(project_id,job_id,title,body,first_revision,last_revision,original_at,at_is_latest_possible_start,size) VALUES(?,?,?,?,1,1,strftime('%Y-%m-%dT%H:%M:%SZ','now'),0,'big')`, visitorProject, id, job.title, body)
		}
	}
	for i, entry := range []map[string]any{
		{"kind": "workstream", "placement": "goal", "title": "Shown goal", "description": "Shown aim", "state": "Draft", "where": "PRIVATE where", "phases": []any{
			map[string]any{"id": "one", "name": "Shown step", "state": "now: shown remark"}, map[string]any{"id": "two", "name": "PRIVATE old step", "state": "later", "archived": true}}},
		{"kind": "workstream", "placement": "area", "title": "Shown area", "phases": []any{map[string]any{"id": "one", "name": "Shown part", "state": "proven"}}},
		{"kind": "section", "title": "PRIVATE section"},
		{"kind": "workstream", "placement": "piece", "title": "PRIVATE archived piece", "archived": true},
	} {
		f.revision = -i
		f.call("POST", "map/entries", entry)
	}
	f.revision = 0
	head, fix := strings.Repeat("a", 40), strings.Repeat("c", 40)
	finding := func(id, title, disposition, sha string) map[string]any {
		out := map[string]any{"source_finding_id": id, "title": title, "detail": title + " detail", "severity": "high", "disposition": disposition, "decision_reason": "", "actor": "", "decided_at": "", "fix_sha": "", "proof_note": "", "resolved_at": ""}
		if disposition != "unadjudicated" {
			out["decision_reason"], out["actor"], out["decided_at"] = "PRIVATE reason", "PRIVATE_actor", "2026-12-20T02:00:00Z"
		}
		if sha != "" {
			out["fix_sha"], out["proof_note"], out["resolved_at"] = sha, "PRIVATE proof", "2026-12-20T03:00:00Z"
		}
		return out
	}
	run := func(channel string, findings ...map[string]any) map[string]any {
		accepted := 0
		for _, one := range findings {
			if one["disposition"] == "accepted" {
				accepted++
			}
		}
		return map[string]any{"source_run_id": "PRIVATE-run-" + channel, "channel": channel, "head_sha": head, "reviewer": "PRIVATE reviewer", "scope": "PRIVATE scope", "outcome": "completed", "attributable": true, "complete": true,
			"started_at": "2026-12-20T00:00:00Z", "finished_at": "2026-12-20T01:00:00Z", "found": len(findings), "accepted": accepted, "routed": 0, "finalized": false, "coverage_limits": []string{"PRIVATE limit"}, "findings": findings}
	}
	f.call("POST", "reviews/observations", map[string]any{"expected_revision": 0, "repository_id": 41, "source": "test", "observed_at": "2026-12-20T04:00:00Z", "retired": []any{}, "queue": []any{map[string]any{
		"number": 7, "title": "A public pull request", "state": "open", "head_sha": head, "base_ref": "main", "base_sha": strings.Repeat("b", 40), "ci_state": "success", "mergeability": "mergeable", "complete": true,
		"runs": []any{
			run("hosted", finding("PRIVATE-h1", "Hosted finding", "rejected", "")),
			run("cli", finding("PRIVATE-c1", "Fixed CLI finding", "accepted", fix), finding("PRIVATE-c2", "PRIVATE open CLI finding", "accepted", ""), finding("PRIVATE-c3", "PRIVATE rejected CLI finding", "rejected", ""), finding("PRIVATE-c4", "PRIVATE new CLI finding", "unadjudicated", "")),
			run("subagent", finding("PRIVATE-s1", "PRIVATE subagent finding", "accepted", fix)),
		},
		"attempts": []any{map[string]any{"source_attempt_id": "PRIVATE-attempt", "channel": "cli", "head_sha": head, "state": "completed", "started_at": "2026-12-20T00:00:00Z", "finished_at": "2026-12-20T01:00:00Z", "duration_seconds": 3600, "source_run_id": "PRIVATE-run-cli", "trigger_id": "PRIVATE-trigger", "provider_review_id": "PRIVATE-review"}},
	}}})
	rows, err := store.DB().Query(`SELECT id,channel FROM review_runs WHERE project_id=?`, visitorProject)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, channel string
		if err := rows.Scan(&id, &channel); err != nil {
			t.Fatal(err)
		}
		f.runs[channel] = id
	}
	// A page on a job that visitors can see.
	var file struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(f.call("POST", "jobs/"+visitorJob(2)+"/files", map[string]any{"caption": "PRIVATE caption", "data": []byte("<!doctype html><html><body><p>PRIVATE page</p></body></html>")}), &file); err != nil || file.ID == "" {
		t.Fatalf("no file was added: %v", err)
	}
	f.file = file.ID
	return f
}

func (f *visitorFixture) sql(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.DB().Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *visitorFixture) call(method, path string, body any) []byte {
	f.t.Helper()
	data, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "/api/v1/projects/"+visitorProject+"/"+path, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer "+f.admin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-FC-Worker", visitorAgent)
	r.Header.Set("Idempotency-Key", fmt.Sprintf("visitor-%s-%d", strings.ReplaceAll(path, "/", "-"), f.revision))
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if w.Code >= 300 {
		f.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	return w.Body.Bytes()
}

func (f *visitorFixture) publish(enabled bool, visitors map[string]any) {
	f.t.Helper()
	input := map[string]any{"expected_revision": f.revision, "enabled": enabled, "manifest": map[string]any{"slug": "public-project", "presentation": map[string]any{"name": "Public project"}, "description": "Open source."}}
	if visitors != nil {
		input["manifest"].(map[string]any)["visitors"] = visitors
	}
	var preview struct {
		SHA string `json:"preview_sha256"`
	}
	if err := json.Unmarshal(f.call("POST", "publication/preview", input), &preview); err != nil {
		f.t.Fatal(err)
	}
	input["preview_sha256"] = preview.SHA
	f.call("PUT", "publication", input)
	f.revision++
}

func (f *visitorFixture) visit(path string) (int, string) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/v1/public/projects/public-project/view"+path, nil)
	r.Header.Set("X-FC-Job-Files", "1")
	f.mux.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// show lets visitors see a job, as its agent's choice does.
func (f *visitorFixture) show(job string) {
	f.t.Helper()
	f.sql(`INSERT INTO job_visitors(project_id,job_id) VALUES(?,?)`, visitorProject, job)
}

// alias is the ID that visitors get instead of a worker's own.
func (f *visitorFixture) alias(worker string) string {
	return "worker_" + f.store.VisitorAlias(worker)
}

func (f *visitorFixture) pages() map[string]string {
	return map[string]string{
		"queue":    "/reviews/queue?view=recent&limit=20&include_observation=true&include_merge_status=true&include_ci_counts=true",
		"pull":     "/reviews/pulls/7?include_merge_status=true",
		"runs":     "/reviews/pulls/7/runs?view=timeline&limit=20",
		"hosted":   "/reviews/runs/" + f.runs["hosted"] + "?view=display&page=true",
		"cli":      "/reviews/runs/" + f.runs["cli"] + "?view=display&page=true",
		"progress": "/reviews/rounds/progress?pull_numbers=7&view=stages&include_activity_evidence=true&include_source_retry=true&include_reply_wait=true&include_queued_since=true&include_deployment_draining=true&include_hosted_cooldown=true&include_chat_limit=true&include_unreadable=true&include_confirmed_start=true&include_queue_place=true",
		"overview": "/map/overview", "changes": "/changes", "active": "/jobs?status=active", "blocked": "/jobs?status=blocked",
		"finished": "/jobs?status=completed&worker_id=" + f.alias(visitorAgent), "workers": "/workers?limit=20", "worker": "/workers/" + f.alias(visitorAgent), "roles": "/roles",
	}
}

var everySwitch = map[string]any{"project": true, "reviews": true, "hosted_findings": true, "cli_findings": true, "changes": true, "jobs": true, "workers": true}

func TestVisitorSeesOnlyPublicParts(t *testing.T) {
	f := newVisitorFixture(t)
	f.publish(true, everySwitch)
	answers := map[string]string{}
	for name, path := range f.pages() {
		code, body := f.visit(path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, code, body)
		}
		for _, private := range []string{"PRIVATE", f.file, visitorProject, visitorAgent, visitorBusy, visitorIdle, f.alias(visitorIdle), visitorJob(1), "project_id\":\"project"} {
			if strings.Contains(body, private) {
				t.Errorf("%s shows %q: %s", name, private, body)
			}
		}
		answers[name] = body
	}
	for name, wanted := range map[string][]string{
		"overview": {"Shown goal", "Shown aim", "Draft", "Shown step", "now: shown remark", "Shown area", "Shown part", `"merged":3310`, `"active_jobs":1`},
		"queue":    {"A public pull request"}, "pull": {"A public pull request"}, "runs": {f.runs["hosted"], f.runs["subagent"]},
		"hosted": {"Hosted finding detail"}, "cli": {"Fixed CLI finding detail", strings.Repeat("c", 40)}, "changes": {"Shown note"},
		"active": {"Shown active job", f.alias(visitorBusy)}, "blocked": {"Shown blocked job"}, "finished": {"Finished job"}, "workers": {"Dot", "Busy", f.alias(visitorBusy)}, "worker": {"Dot", f.alias(visitorAgent)}, "roles": {"coordinator", f.alias(visitorAgent)},
	} {
		for _, text := range wanted {
			if !strings.Contains(answers[name], text) {
				t.Errorf("%s doesn't show %q: %s", name, text, answers[name])
			}
		}
	}
	for _, path := range []string{
		"/jobs", "/jobs?status=parked", "/jobs?status=open", "/jobs?status=completed", "/workers?include_retired=true", "/workers/" + f.alias(visitorIdle), "/workers/" + visitorAgent, "/jobs?status=completed&worker_id=" + visitorAgent, "/workers/" + f.alias(visitorAgent) + "/role-brief",
		"/reviews/runs/" + f.runs["subagent"] + "?view=display&page=true", "/reviews/pulls/7/attempts", "/reviews/next", "/reviews/deferred", "/jobs/" + visitorJob(1), "/changes?days=30", "/inbox/" + visitorAgent, "/health/issues", "/map/entries", "/map/editorial",
		"/jobs/" + visitorJob(2) + "/files/" + f.file, "/jobs/" + visitorJob(2) + "/files/" + f.file + "/view", "/reviews/record-holds", "/vars",
		"/reviews/pulls/7%2Fattempts", "/reviews/pulls/..%2F..%2Fjobs", "/reviews/queue?cursor=bm9wZQ", "/reviews/queue?worker_id=" + visitorAgent,
	} {
		if code, body := f.visit(path); code < 400 || code >= 500 || strings.Contains(body, "PRIVATE") {
			t.Errorf("%s answered %d %s", path, code, body)
		}
	}
}

func TestVisitorPagesFollowTheirSwitches(t *testing.T) {
	f := newVisitorFixture(t)
	pages := f.pages()
	if code, _ := f.visit(""); code != http.StatusNotFound {
		t.Fatalf("an unpublished project answered %d", code)
	}
	open := func(name string, wanted ...string) {
		t.Helper()
		for page, path := range pages {
			want := http.StatusNotFound
			for _, one := range wanted {
				if one == page {
					want = http.StatusOK
				}
			}
			if code, body := f.visit(path); code != want {
				t.Errorf("%s: %s answered %d %s", name, page, code, body)
			}
		}
	}
	f.publish(true, nil)
	open("everything is off at first")
	if code, body := f.visit(""); code != http.StatusOK || strings.Contains(body, "true") || strings.Contains(body, "open/source") {
		t.Fatalf("%d %s", code, body)
	}
	f.publish(true, map[string]any{"project": true})
	open("project", "overview")
	if _, body := f.visit(pages["overview"]); !strings.Contains(body, `"active_jobs":0`) {
		t.Errorf("the Project page counts jobs that visitors can't open: %s", body)
	}
	f.publish(true, map[string]any{"reviews": true})
	open("reviews", "queue", "pull", "runs", "progress")
	f.publish(true, map[string]any{"reviews": true, "hosted_findings": true})
	open("hosted", "queue", "pull", "runs", "progress", "hosted")
	f.publish(true, map[string]any{"cli_findings": true})
	open("findings need reviews")
	f.publish(true, map[string]any{"changes": true})
	open("changes", "changes")
	f.publish(true, map[string]any{"jobs": true})
	open("jobs", "active", "blocked", "workers")
	f.publish(true, map[string]any{"workers": true})
	f.sql(`INSERT INTO jobs(project_id,id,title,brief,status,revision,created_at,updated_at) VALUES(?,?,'Nobody has this','PRIVATE brief','active',1,'2026-12-20T00:00:00Z','2026-12-20T00:00:00Z')`, visitorProject, visitorJob(6))
	f.sql(`INSERT INTO job_progress(project_id,job_id,job_revision,summary,next,blocker,evidence_json) VALUES(?,?,1,'','','','[]')`, visitorProject, visitorJob(6))
	open("workers", "active", "blocked", "finished", "workers", "worker", "roles")
	if _, body := f.visit(pages["active"]); strings.Contains(body, "Nobody has this") || !strings.Contains(body, "Shown active job") {
		t.Errorf("Workers alone shows only jobs that somebody has: %s", body)
	}

	f.publish(true, everySwitch)
	f.sql(`INSERT INTO project_archives(project_id,archived_at,actor_id) VALUES(?,'2026-12-20T00:00:00Z','actor')`, visitorProject)
	open("archived")
	f.sql(`DELETE FROM project_archives`)
	f.publish(false, everySwitch)
	open("unpublished")
}

func TestVisitorNeedsAPublicRepository(t *testing.T) {
	f := newVisitorFixture(t)
	f.publicRepo = false
	f.publish(true, everySwitch)
	for name, path := range f.pages() {
		code, _ := f.visit(path)
		if private := strings.HasPrefix(path, "/reviews/"); private != (code == http.StatusNotFound) {
			t.Errorf("%s answered %d", name, code)
		}
	}
	if _, body := f.visit("/map/overview"); strings.Contains(body, "pulls") || !strings.Contains(body, "Shown goal") {
		t.Errorf("the Project page of a private repository: %s", body)
	}
	if _, body := f.visit(""); strings.Contains(body, "open/source") || !strings.Contains(body, `"reviews":false`) || !strings.Contains(body, `"jobs":true`) {
		t.Fatal(body)
	}
}

// With everything switched on, every signed-in route still refuses a visitor.
func TestSignedInRoutesStillRefuseVisitors(t *testing.T) {
	f := newVisitorFixture(t)
	f.publish(true, everySwitch)
	blank := regexp.MustCompile(`\{[^}]*\}`)
	checked := 0
	for _, pattern := range f.mux.PermissionPatterns() {
		method, path, ok := strings.Cut(pattern, " ")
		if route, _ := permissions.HTTP(pattern); !ok || route.Rule.Level == permissions.Public {
			continue
		}
		path = strings.NewReplacer("{project_id}", visitorProject, "{issue_id}", "health_issue_"+strings.Repeat("a", 32), "workers/presence", "workers/presence?worker_ids="+visitorAgent).Replace(path)
		path = blank.ReplaceAllString(path, "1")
		for _, header := range []string{"", "X-FC-Visitor"} {
			r := httptest.NewRequest(method, path, strings.NewReader("{}"))
			if header != "" {
				r.Header.Set(header, visitorProject)
				r.Header.Set("Authorization", "Bearer visitor")
			}
			w := httptest.NewRecorder()
			f.mux.ServeHTTP(w, r)
			// Some changes look at the request's form or origin before who sent it.
			early := method != http.MethodGet && (w.Code == http.StatusBadRequest || w.Code == http.StatusForbidden)
			// A job file's own address takes only the website's cookie, never a key.
			early = early || strings.HasSuffix(pattern, "/files/{file_id}/view") && header != "" && w.Code == http.StatusForbidden
			if w.Code != http.StatusUnauthorized && !early || strings.Contains(w.Body.String(), "PRIVATE") {
				t.Errorf("%s answered %d %s", pattern, w.Code, w.Body)
			}
		}
		checked++
	}
	if checked < 200 {
		t.Fatalf("only %d routes checked", checked)
	}
}

// A picture's own address signs in with a cookie, so it is the one a visitor
// could be sent. It opens nothing without that sign-in.
func TestVisitorCannotOpenAJobFile(t *testing.T) {
	f := newVisitorFixture(t)
	f.publish(true, everySwitch)
	path := "/api/v1/projects/" + visitorProject + "/jobs/" + visitorJob(2) + "/files/" + f.file
	for _, address := range []string{path, path + "/view", path + "/view?session=browser_" + strings.Repeat("a", 32), path + "/view?session=browser_" + strings.Repeat("a", 32) + "&project=" + visitorProject} {
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, httptest.NewRequest("GET", address, nil))
		if w.Code < 400 || w.Code >= 500 || strings.Contains(w.Body.String(), "PRIVATE") {
			t.Errorf("%s answered %d %s", address, w.Code, w.Body)
		}
	}
	if !bytes.Contains(f.call("GET", "jobs/"+visitorJob(2)+"/files/"+f.file, nil), []byte("PRIVATE caption")) {
		t.Error("the project's own agent can't read the file")
	}
}

// Hidden jobs leave no gap: every page but the last is full, and the last one
// says that nothing follows.
func TestVisitorCannotCountHiddenJobs(t *testing.T) {
	f := newVisitorFixture(t)
	add := func(n int, title, status, worker string) string {
		id := visitorJob(n)
		f.sql(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at) VALUES(?,?,?,'PRIVATE brief',?,?,1,'2026-12-20T00:00:00Z','2026-12-20T00:00:00Z')`, visitorProject, id, title, worker, status)
		f.sql(`INSERT INTO job_progress(project_id,job_id,job_revision,summary,next,blocker,evidence_json) VALUES(?,?,1,'','','','[]')`, visitorProject, id)
		return id
	}
	// Around the shown ones, and last in every order.
	for n, status := range map[int]string{10: "active", 11: "active", 13: "active", 20: "completed", 22: "completed", 23: "completed"} {
		add(n, "PRIVATE hidden", status, visitorBusy)
	}
	f.show(add(12, "Another active job", "active", visitorBusy))
	f.show(add(21, "Another finished job", "completed", visitorBusy))
	f.publish(true, everySwitch)
	for path, want := range map[string]int{
		"/jobs?status=active": 2, "/jobs?status=active&worker_id=" + f.alias(visitorBusy): 2, "/jobs?status=blocked": 1,
		"/jobs?status=completed&worker_id=" + f.alias(visitorBusy): 1, "/workers?": 2,
	} {
		cursor, seen := "", 0
		for {
			code, body := f.visit(path + "&limit=1" + cursor)
			var page struct {
				Items   []map[string]any `json:"items"`
				HasMore bool             `json:"has_more"`
				Cursor  string           `json:"cursor"`
			}
			if err := json.Unmarshal([]byte(body), &page); code != http.StatusOK || err != nil || len(page.Items) != 1 || strings.Contains(body, "PRIVATE") {
				t.Fatalf("%s: %d %s", path, code, body)
			}
			seen++
			if page.HasMore != (seen < want) || page.HasMore != (page.Cursor != "") {
				t.Fatalf("%s says more=%t after %d of %d", path, page.HasMore, seen, want)
			}
			if !page.HasMore {
				break
			}
			cursor = "&cursor=" + page.Cursor
		}
	}
	// This worker has only a hidden job, so it answers like one that doesn't exist.
	for _, path := range []string{"/workers/%s", "/jobs?status=completed&worker_id=%s", "/jobs?status=active&worker_id=%s"} {
		code, body := f.visit(fmt.Sprintf(path, f.alias(visitorIdle)))
		unknown, other := f.visit(fmt.Sprintf(path, "worker_"+strings.Repeat("f", 32)))
		request := regexp.MustCompile(`request_[0-9a-f]+`)
		if code != unknown || request.ReplaceAllString(body, "") != request.ReplaceAllString(other, "") {
			t.Errorf("%s tells a hidden worker from none: %d %s, %d %s", path, code, body, unknown, other)
		}
	}
}

// Whoever has a job decides whether visitors see it, and a change counts at
// once, although visitors share a kept copy of each page.
func TestVisitorSeesAJobOnlyWhileItsAgentAllowsIt(t *testing.T) {
	f := newVisitorFixture(t)
	f.publish(true, everySwitch)
	sees := func(title string) bool {
		t.Helper()
		_, list := f.visit("/jobs?status=active")
		_, overview := f.visit("/map/overview")
		if want := fmt.Sprintf(`"active_jobs":%d`, strings.Count(list, `"title"`)); !strings.Contains(overview, want) {
			t.Fatalf("the count differs from the list: want %s in %s", want, overview)
		}
		return strings.Contains(list, title)
	}
	if !sees("Shown active job") {
		t.Fatal("the job doesn't show")
	}
	f.call("POST", "jobs", map[string]any{"title": "Nobody decided", "status": "active"})
	if sees("Nobody decided") {
		t.Fatal("a job shows although its creator said nothing")
	}
	f.call("PATCH", "jobs/"+visitorJob(1), map[string]any{"expected_revision": 1, "show_visitors": false})
	if sees("Shown active job") {
		t.Fatal("a job still shows after it was hidden")
	}
	if _, changes := f.visit("/changes"); strings.Contains(changes, "Shown note") {
		t.Fatal("a hidden job's note still shows")
	}
}

func TestVisitorCannotReuseAnotherRepositorysPublicAnswer(t *testing.T) {
	f := newVisitorFixture(t)
	f.publish(true, everySwitch)
	queue := f.pages()["queue"]
	if code, _ := f.visit(queue); code != http.StatusOK {
		t.Fatalf("public queue answered %d", code)
	}
	f.sql("UPDATE projects SET github_repository_id=42 WHERE id=?", visitorProject)
	if code, body := f.visit(queue); code != http.StatusNotFound {
		t.Fatalf("queue of replacement repository answered %d: %s", code, body)
	}
	if code, body := f.visit(""); code != http.StatusOK || strings.Contains(body, "open/source") || !strings.Contains(body, `"reviews":false`) || !strings.Contains(body, `"jobs":true`) {
		t.Fatalf("index after replacement: %d %s", code, body)
	}
	if code, body := f.visit("/map/overview"); code != http.StatusOK || strings.Contains(body, "pulls") || !strings.Contains(body, "Shown goal") || strings.Contains(body, "PRIVATE") {
		t.Fatalf("overview after replacement: %d %s", code, body)
	}
}
