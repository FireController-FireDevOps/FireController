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

// Where visitors could see jobs, each one keeps what they saw. Elsewhere every
// job starts hidden, also when the settings listed none.
func TestVisitorsUpgradeKeepsWhatVisitorsSaw(t *testing.T) {
	for name, test := range map[string]struct {
		enabled  int
		visitors string
		open     bool
		left     string
	}{
		"open":             {1, `{"reviews":true,"jobs":true,"hidden_jobs":["HIDDEN"]}`, true, `{"reviews":true,"jobs":true}`},
		"open, notes only": {1, `{"changes":true}`, true, `{"changes":true}`},
		"open, workers":    {1, `{"workers":true}`, true, `{"workers":true}`},
		"no switches":      {1, ``, false, ``},
		"other switches":   {1, `{"project":true,"reviews":true}`, false, `{"project":true,"reviews":true}`},
		"only a list":      {1, `{"hidden_jobs":["HIDDEN"]}`, false, ``},
		"unpublished":      {0, `{"jobs":true,"hidden_jobs":["HIDDEN"]}`, false, `{"jobs":true}`},
		"no public page":   {-1, ``, false, ``},
	} {
		t.Run(name, func(t *testing.T) {
			f := newQuestionFixture(t)
			listed, active, parked := f.job(f.builder, "active"), f.job(f.builder, "active"), f.job(f.builder, "parked")
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := f.store.DB().Exec(query, args...); err != nil {
					t.Fatal(err)
				}
			}
			manifest, err := publicsitemodel.NormalizeManifest(publicsitemodel.Manifest{Slug: "page", Presentation: presentationmodel.Config{Name: "Demo"}, Description: "Fast & <small> “words” \u2028 \\ \"here\""})
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			with := func(visitors string) string {
				if visitors == "" {
					return string(data)
				}
				return strings.TrimSuffix(string(data), "}") + `,"visitors":` + visitors + "}"
			}
			if test.enabled >= 0 {
				exec(`INSERT INTO project_publications(project_id,revision,slug,enabled,manifest_json,round_salt,generation,public_revision,public_updated_at,refresh_error) VALUES(?,1,'page',?,?,'s','g',0,'','')`, f.project, test.enabled, with(strings.ReplaceAll(test.visitors, "HIDDEN", listed)))
			}
			exec(`DROP TABLE job_visitors`)
			exec(`UPDATE metadata SET value='27' WHERE key='schema:jobs'`)
			if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
				t.Fatal(err)
			}
			if match, err := core.MatchesBaselineSchema(t.Context(), f.store.DB()); err != nil || !match {
				t.Fatalf("upgraded schema differs from baseline: %v", err)
			}
			if got := f.shown(active); got != test.open || f.shown(parked) != test.open {
				t.Errorf("jobs shown: %t, want %t", got, test.open)
			}
			if got, want := f.shown(listed), test.open && !strings.Contains(test.visitors, "HIDDEN"); got != want {
				t.Errorf("listed job shown: %t, want %t", got, want)
			}
			if test.enabled < 0 {
				return
			}
			var stored string
			if err := f.store.DB().QueryRow(`SELECT manifest_json FROM project_publications WHERE project_id=?`, f.project).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != with(test.left) {
				t.Errorf("settings became %s", stored)
			}
			// The settings must stay exactly as this version would write them.
			if kept, err := publicsitemodel.DecodeRetainedManifest([]byte(stored)); err != nil {
				t.Error(err)
			} else if again, _ := json.Marshal(kept); string(again) != stored {
				t.Errorf("settings are no longer canonical: %s", again)
			}
		})
	}
}

// Two projects in one database: the closed one never follows the open one.
func TestVisitorsUpgradeKeepsAClosedProjectHidden(t *testing.T) {
	f := newQuestionFixture(t)
	open := f.job(f.builder, "active")
	closed := f.createProject("closed", "example/closed")
	var made receipt
	decodeResponse(t, f.want(f.call("POST", "/api/v1/projects/"+closed+"/jobs", f.admin, "closed-job", map[string]any{"title": "Private", "status": "active"}), 201, ""), &made)
	for project, manifest := range map[string]string{f.project: `{"visitors":{"jobs":true}}`, closed: `{}`} {
		if _, err := f.store.DB().Exec(`INSERT INTO project_publications(project_id,revision,slug,enabled,manifest_json,round_salt,generation,public_revision,public_updated_at,refresh_error) VALUES(?,1,?,1,?,'s','g',0,'','')`, project, project, manifest); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.DB().Exec(`DROP TABLE job_visitors; UPDATE metadata SET value='27' WHERE key='schema:jobs'`); err != nil {
		t.Fatal(err)
	}
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	var shown string
	if err := f.store.DB().QueryRow(`SELECT group_concat(project_id||' '||job_id) FROM job_visitors`).Scan(&shown); err != nil || shown != f.project+" "+open {
		t.Fatalf("shown after the upgrade: %q, want only %s: %v", shown, open, err)
	}
}
