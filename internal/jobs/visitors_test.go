package jobs_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/presentationmodel"
	"github.com/FireController-FireDevOps/FireController/internal/publicsitemodel"
)

func (f *questionFixture) shown(job string) bool {
	f.t.Helper()
	r := f.request("GET", "/api/v1/projects/"+f.project+"/jobs/"+job)
	r.Header.Set("X-FC-Job-Visitors", "1")
	var out struct {
		Show *bool `json:"show_visitors"`
	}
	decodeResponse(f.t, f.want(f.serve(r), 200, ""), &out)
	if out.Show == nil {
		f.t.Fatal("the job doesn't say whether visitors can see it")
	}
	return *out.Show
}

func TestJobsStayHiddenFromVisitorsUnlessSomeoneSaysOtherwise(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	if f.shown(job) {
		t.Fatal("a job shows although nobody said so")
	}
	if plain := f.call("GET", "/api/v1/projects/"+f.project+"/jobs/"+job, f.token, "", nil).Body.String(); strings.Contains(plain, "show_visitors") {
		t.Fatal("a client that did not ask got show_visitors")
	}
	var made receipt
	decodeResponse(t, f.want(f.agent("POST", "/jobs", f.asker, map[string]any{"title": "Open", "status": "active", "show_visitors": true}), 201, ""), &made)
	if !f.shown(made.ID) {
		t.Fatal("the creator's yes was lost")
	}

	// An agent can change its mind, also once the job is finished.
	f.edit(made.ID, f.builder, 200, "", map[string]any{"title": "Still open"})
	if !f.shown(made.ID) {
		t.Fatal("another edit hid the job")
	}
	f.edit(made.ID, f.builder, 200, "", map[string]any{"status": "completed", "result": map[string]any{"delivered": "Built"}, "what_changed": map[string]any{"size": "none"}})
	for _, show := range []bool{false, true, false} {
		f.edit(made.ID, f.builder, 200, "", map[string]any{"show_visitors": show})
		if f.shown(made.ID) != show {
			t.Fatalf("a finished job didn't change to %t", show)
		}
	}
	before := f.finish(made.ID).Revision
	f.edit(made.ID, f.builder, 200, "", map[string]any{"show_visitors": false})
	if f.finish(made.ID).Revision != before {
		t.Fatal("saying the same again counted as a change")
	}

	// The button on the job's page is for managers.
	path := "/api/v1/projects/" + f.project + "/jobs/" + job + "/visitors"
	manager := f.login(f.admin, f.project)
	f.want(f.browse(manager, "PUT", path, map[string]any{"show_visitors": true}), 200, "")
	if !f.shown(job) {
		t.Fatal("the button didn't show the job")
	}
	f.want(f.browse(manager, "PUT", path, map[string]any{}), 400, "validation_failed")
	f.want(f.browse(f.person(samLogin, "Sam"), "PUT", path, map[string]any{"show_visitors": false}), 403, "")
	if !f.shown(job) {
		t.Fatal("someone who doesn't manage the project hid a job")
	}
}

// Every job keeps what visitors saw before the upgrade, and the settings no
// longer list the hidden ones.
func TestVisitorsUpgradeKeepsWhatVisitorsSaw(t *testing.T) {
	f := newQuestionFixture(t)
	open, hidden, finished := f.job(f.builder, "active"), f.job(f.builder, "active"), f.job(f.builder, "parked")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	other := f.createProject("elsewhere", "example/elsewhere")
	for project, visitors := range map[string]string{f.project: `{"changes":true,"jobs":true,"hidden_jobs":["` + hidden + `"]}`, other: `{"hidden_jobs":["` + hidden + `"]}`} {
		manifest, err := publicsitemodel.NormalizeManifest(publicsitemodel.Manifest{Slug: "page-" + strings.ToLower(project[len(project)-8:]), Presentation: presentationmodel.Config{Name: "Demo"}, Description: "Fast & <small> “words” \u2028 \\ \"here\""})
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		stored := strings.TrimSuffix(string(data), "}") + `,"visitors":` + visitors + "}"
		exec(`INSERT INTO project_publications(project_id,revision,slug,enabled,manifest_json,round_salt,generation,public_revision,public_updated_at,refresh_error) VALUES(?,1,?,0,?,'s','g',0,'','')`, project, manifest.Slug, stored)
	}
	exec(`DROP TABLE job_visitors`)
	exec(`UPDATE metadata SET value='27' WHERE key='schema:jobs'`)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if match, err := core.MatchesBaselineSchema(t.Context(), f.store.DB()); err != nil || !match {
		t.Fatalf("upgraded schema differs from baseline: %v", err)
	}
	if !f.shown(open) || f.shown(hidden) || !f.shown(finished) {
		t.Fatalf("shown after the upgrade: %t %t %t", f.shown(open), f.shown(hidden), f.shown(finished))
	}
	for project, want := range map[string]*publicsitemodel.Visitors{f.project: {Changes: true, Jobs: true}, other: nil} {
		var stored string
		if err := f.store.DB().QueryRow(`SELECT manifest_json FROM project_publications WHERE project_id=?`, project).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		manifest, err := publicsitemodel.DecodeRetainedManifest([]byte(stored))
		if err != nil {
			t.Fatalf("%v: %s", err, stored)
		}
		if again, _ := json.Marshal(manifest); string(again) != stored {
			t.Fatalf("stored settings are no longer canonical:\n%s\n%s", stored, again)
		}
		if (manifest.Visitors == nil) != (want == nil) || want != nil && *manifest.Visitors != *want {
			t.Fatalf("switches became %+v, want %+v", manifest.Visitors, want)
		}
	}
}
