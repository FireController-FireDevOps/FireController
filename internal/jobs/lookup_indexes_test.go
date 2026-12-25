package jobs_test

import (
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestLookupIndexUpgradeMatchesTheBaseline(t *testing.T) {
	a, _, _, _, _ := progressFixture(t)
	if _, err := a.store.DB().Exec(`DROP TABLE job_visitors; DROP TABLE reply_pushes; DROP TABLE job_files;
 DROP INDEX job_change_entries_recent;
 DROP INDEX coordination_import_records_revision;
 UPDATE metadata SET value='24' WHERE key='schema:jobs';
 UPDATE metadata SET value='2' WHERE key='schema:coordination_import'`); err != nil {
		t.Fatal(err)
	}
	if err := jobs.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	if err := coordimport.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	if match, err := core.MatchesBaselineSchema(t.Context(), a.store.DB()); err != nil || !match {
		t.Fatalf("upgraded schema differs from baseline: %v", err)
	}
}

// Old entries are kept for good, so reading recent ones must not cost more as
// they pile up. An entry with an unreadable date still makes the read fail.
func TestRecentChangesDoNotReadOldOnes(t *testing.T) {
	a, project, token, _, path := progressFixture(t)
	job := path[len("/api/v1/projects/"+project+"/jobs/"):]
	add := func(from, count int, at string) {
		t.Helper()
		if _, err := a.store.DB().Exec(`WITH RECURSIVE seq(n) AS (SELECT ? UNION ALL SELECT n+1 FROM seq WHERE n<?)
 INSERT INTO job_change_entries(project_id,job_id,title,body,first_revision,last_revision,original_at,at_is_latest_possible_start)
 SELECT ?,?,printf('Note %06d',n),printf('%0300d',n),n,n,?,0 FROM seq`, from, from+count-1, project, job, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.store.DB().Exec(`INSERT OR IGNORE INTO job_summaries(project_id,job_id,revision,job_revision,title,body,actor_id,worker_id,created_at)
 VALUES(?,?,1,1,'Note','Body','synthetic-actor','','2026-12-24T00:00:00Z')`, project, job); err != nil {
		t.Fatal(err)
	}
	a.store.DB().SetMaxOpenConns(1) // PagesRead counts one connection
	url := "/api/v1/projects/" + project + "/changes"
	read := func() (pages int64, items []jobs.Change) {
		t.Helper()
		pages = int64(fixturestore.PagesRead(t, a.store.DB(), func() {
			r := a.call("GET", url, token, "", nil)
			progressOK(t, r, 200)
			var out jobs.Changes
			decodeResponse(t, r, &out)
			items = out.Items
		}))
		return pages, items
	}
	now := time.Now().UTC()
	add(1, 20, now.Add(-time.Hour).Format(time.RFC3339Nano))
	few, _ := read()
	add(1000, 20_000, now.AddDate(0, 0, -90).Format(time.RFC3339Nano))
	many, items := read()
	t.Logf("%d pages with no old entries, %d with 20,000", few, many)
	if len(items) != 20 || items[0].Title != "Note 000001" || items[19].Title != "Note 000020" {
		t.Fatalf("%d recent entries: %+v", len(items), items)
	}
	if few == 0 || many > few+20 {
		t.Fatalf("%d pages read with 20,000 old entries, %d without", many, few)
	}
	add(50_000, 1, "not a time")
	if r := a.call("GET", url, token, "", nil); r.Code == 200 {
		t.Fatal("an unreadable date was ignored")
	}
}
