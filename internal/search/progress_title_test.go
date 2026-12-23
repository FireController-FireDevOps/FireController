package search

import (
	"database/sql"
	"strings"
	"testing"
)

func TestProgressTitleRenamesRefreshOnlyChangedSources(t *testing.T) {
	f := newFixture(t)
	job := f.job("one", "Oldtitle", "Private brief")
	other := f.job("one", "Other title", "Other brief")
	f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "retainedkeyword"}})
	f.write("PATCH", "project_one/jobs/"+other, map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "otherkeyword"}})
	f.must(f.index.follow(t.Context()))

	assertMatch := func(query string) {
		t.Helper()
		if got := f.search("one", query, "&kind=job"); len(got.Items) != 1 || got.Items[0].ID != job || got.Counts.Job != 1 {
			t.Fatalf("%q did not find renamed job: %+v", query, got)
		}
	}
	assertAbsent := func(query string) {
		t.Helper()
		if got := f.search("one", query, "&kind=job"); len(got.Items) != 0 || got.Counts.Job != 0 {
			t.Fatalf("%q still matches replaced title: %+v", query, got)
		}
	}
	assertMatch("oldtitle retainedkeyword")

	// Unchanged immutable progress must not be rebuilt on ordinary job
	// events or on a full comparison. Fail on any existing source deletion.
	_, err := f.index.writer.Exec(`CREATE TRIGGER preserve_progress BEFORE DELETE ON sources WHEN OLD.source='progress'
		BEGIN SELECT RAISE(ABORT,'unexpected progress rebuild'); END`)
	f.must(err)
	f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": 2, "progress": map[string]any{"summary": "currentkeyword"}})
	f.must(f.index.follow(t.Context()))
	f.must(f.index.compare(t.Context()))
	_, err = f.index.writer.Exec(`DROP TRIGGER preserve_progress`)
	f.must(err)

	// Rename may replace this job's progress sources only.
	_, err = f.index.writer.Exec(`CREATE TRIGGER preserve_other_progress BEFORE DELETE ON docs WHEN OLD.owner<>'` + job + `'
		AND EXISTS(SELECT 1 FROM sources WHERE id=OLD.source_id AND source='progress')
		BEGIN SELECT RAISE(ABORT,'unexpected other-job progress rebuild'); END`)
	f.must(err)
	// Exercise replace's actual deletion order so a vacuous guard cannot
	// let unrelated progress disappear or be needlessly rebuilt.
	var otherProgress string
	f.must(f.index.writer.QueryRow(`SELECT s.key FROM sources s JOIN docs d ON d.source_id=s.id
		WHERE s.source='progress' AND d.owner=?`, other).Scan(&otherProgress))
	err = f.index.write(t.Context(), func(tx *sql.Tx) error {
		return replace(t.Context(), tx, ref{"project_one", sourceProgress, otherProgress}, false, sourceVersion{}, nil)
	})
	if err == nil || !strings.Contains(err.Error(), "unexpected other-job progress rebuild") {
		t.Fatalf("unrelated progress replacement was not rejected by the guard: %v", err)
	}
	f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": 3, "title": "Newtitle"})
	f.must(f.index.follow(t.Context()))
	assertMatch("newtitle retainedkeyword")
	assertMatch("newtitle currentkeyword")
	assertAbsent("oldtitle retainedkeyword")

	// A periodic comparison repairs a rename even without following events.
	f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": 4, "title": "Finaltitle"})
	f.must(f.index.compare(t.Context()))
	assertMatch("finaltitle retainedkeyword")
	assertMatch("finaltitle currentkeyword")
	assertAbsent("newtitle retainedkeyword")
}
