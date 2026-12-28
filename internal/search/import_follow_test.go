package search

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/fixturestore/retiredcoordimport"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/coordimportmodel"
	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestFollowIndexesExactCoordinationImportBatch(t *testing.T) {
	f := newFixture(t)
	f.must(inbox.EnsureSchema(t.Context(), f.store))
	f.must(coordimport.EnsureSchema(t.Context(), f.store))
	inbox.Register(f.mux, f.store)
	retiredcoordimport.Register(f.mux, f.store)

	// Use the real prepared import endpoint, which writes one scoped event
	// per batch rather than emitting synthetic job/progress history events.
	importJob := func(project string, repository, revision int64, key, title, word string, replay ...bool) string {
		t.Helper()
		worker := "worker_" + project
		batch := coordimport.Batch{
			Version: 1, RepositoryID: repository, ExpectedRevision: &revision,
			Source: "search-import-fixture", SourceSHA256: strings.Repeat("a", 64),
			Jobs: []coordimportmodel.PreparedJob{{
				SourceKey: key, Title: title, Brief: "Imported brief", WorkerID: worker,
				Status: "active", SourceRevision: 2,
				CreatedAt: "2024-01-01T00:00:00Z", UpdatedAt: "2024-01-03T00:00:00Z",
				Checkpoints: []coordimportmodel.PreparedCheckpoint{{
					SourceKey: "old", ActorID: "historical-actor", WorkerID: worker,
					Done: word, Next: "continued historical work", CreatedAt: "2024-01-02T00:00:00Z",
				}, {
					SourceKey: "new", ActorID: "historical-actor", WorkerID: worker,
					Done: "laterprogress", Next: "continue current work", CreatedAt: "2024-01-03T00:00:00Z",
				}},
			}},
		}
		base := "project_" + project + "/coordination/imports/"
		w := f.call("POST", base+"preview", f.admin, batch)
		var preview coordimport.Preview
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &preview) != nil {
			t.Fatalf("import preview: %d %s", w.Code, w.Body)
		}
		w = f.call("POST", base+"apply", f.admin, coordimport.ApplyRequest{PreviewSHA256: preview.PreviewSHA256, Batch: batch})
		var receipt coordimport.Receipt
		wantRevision, wantOutcome := revision+1, "imported"
		if len(replay) != 0 && replay[0] {
			wantRevision, wantOutcome = revision, "unchanged"
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.Revision != wantRevision || receipt.Outcome != wantOutcome || len(receipt.Mappings) != 1 {
			t.Fatalf("import apply: %d %s", w.Code, w.Body)
		}
		return receipt.Mappings[0].JobID
	}
	assertMatch := func(project, query, id string) {
		t.Helper()
		if got := f.search(project, query, "&kind=job"); len(got.Items) != 1 || got.Counts.Job != 1 || got.Items[0].ID != id {
			t.Fatalf("%q did not find imported job: %+v", query, got)
		}
	}

	assertProgress := func(project, query, id, field, at string) {
		t.Helper()
		got := f.search(project, query, "&kind=job")
		if len(got.Items) != 1 || got.Items[0].ID != id || got.Items[0].Field != field ||
			(at != "" && got.Items[0].At != at) {
			t.Fatalf("%q progress classification: %+v", query, got)
		}
	}

	old := importJob("one", 700, 0, "old", "Oldjob", "previouscheckpoint")
	// Project two has a batch at the revision about to be imported in one.
	importJob("two", 701, 0, "first", "Foreignfirst", "foreignhistory")
	other := importJob("two", 701, 1, "second", "Foreignsecond", "anotherhistory")
	f.must(f.index.follow(t.Context()))
	assertMatch("one", "oldjob previouscheckpoint", old)
	// Both imported checkpoints have the same job revision. Only the newest
	// retained sequence owns current progress, regardless of revision equality.
	assertProgress("one", "previouscheckpoint", old, "earlier_progress", "2024-01-02T00:00:00Z")
	assertProgress("one", "laterprogress", old, "progress", "2024-01-03T00:00:00Z")
	assertMatch("two", "foreignsecond anotherhistory", other)
	// Indexing the new batch must not rewrite an earlier (or another
	// project's) job. Replacing any already-indexed job is a test failure.
	_, err := f.index.writer.Exec(`CREATE TRIGGER preserve_imported_jobs BEFORE DELETE ON sources WHEN OLD.source='job'
		BEGIN SELECT RAISE(ABORT,'unexpected existing job rebuild'); END`)
	f.must(err)

	// Populate unrelated progress without new events. The import follower
	// should neither walk those rows nor use the periodic full comparison.
	tx, err := f.store.DB().Begin()
	f.must(err)
	const series = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d) `
	_, err = tx.Exec(fmt.Sprintf(series+`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at)
		SELECT 'project_one','unrelated_'||i,'Unrelated job','No evidence','worker_one','active',1,'2024-01-01T00:00:00Z','2024-01-01T00:00:00Z' FROM n`, 1000))
	f.must(err)
	_, err = tx.Exec(fmt.Sprintf(series+`INSERT INTO job_progress_history(id,project_id,job_id,job_revision,actor_id,worker_id,summary,next,blocker,evidence_json,created_at)
		SELECT 'unrelated_progress_'||i,'project_one','unrelated_'||(1+i%%1000),1,'actor','worker_one','unrelatedkeyword'||printf('%%.*c',1000,'x '),'','','[]','2024-01-01T00:00:00Z' FROM n`, 20000))
	f.must(err)
	// Representative retained mapping history (same project, earlier batch),
	// with large original provenance bodies. The follower reads only the
	// mapping IDs, never those original payloads or historical progress.
	_, err = tx.Exec(fmt.Sprintf(series+`INSERT INTO coordination_import_records(project_id,source,source_key,job_id,import_revision,item_sha256,source_sha256,item_json,created_at)
		SELECT 'project_one','past_import','past_'||i,'unrelated_'||i,1,printf('%%064d',0),printf('%%064d',0),printf('%%.*c',4096,'x'),'2024-01-01T00:00:00Z' FROM n`, 500))
	f.must(err)
	f.must(tx.Commit())

	plan, err := f.store.DB().Query("EXPLAIN QUERY PLAN "+importedJobRefsSQL, "project_one", 2)
	f.must(err)
	var projectSeek bool
	for plan.Next() {
		var id, parent, aux int
		var detail string
		f.must(plan.Scan(&id, &parent, &aux, &detail))
		projectSeek = projectSeek || strings.Contains(detail, "SEARCH coordination_import_records") && strings.Contains(detail, "(project_id=?)")
	}
	f.must(plan.Err())
	f.must(plan.Close())
	if !projectSeek {
		t.Fatal("import mapping lookup did not seek on its project prefix")
	}
	id := importJob("one", 700, 1, "new", "Newjob", "historicalcheckpoint")
	f.store.DB().SetMaxOpenConns(1)
	pages := fixturestore.PagesRead(t, f.store.DB(), func() { f.must(f.index.follow(t.Context())) })
	t.Logf("one import batch: %d database pages", pages)
	if pages > 1200 {
		t.Fatalf("import follow read %d database pages, likely scanning unrelated progress", pages)
	}
	assertMatch("one", "newjob historicalcheckpoint", id)
	assertMatch("one", "newjob laterprogress", id)
	if got := f.search("one", "foreignsecond anotherhistory", "&kind=job"); len(got.Items) != 0 || got.Counts.Job != 0 {
		t.Fatalf("cross-project import search: %+v", got)
	}

	// A native edit of an imported job must appear normally, and replaying
	// the original preserved snapshot cannot reset its current progress.
	_, err = f.index.writer.Exec(`DROP TRIGGER preserve_imported_jobs`)
	f.must(err)
	f.write("PATCH", "project_one/jobs/"+id, map[string]any{
		"expected_revision": 1, "title": "Renamedjob", "progress": map[string]any{"summary": "nativekeyword"},
	})
	f.must(f.index.follow(t.Context()))
	assertMatch("one", "renamedjob nativekeyword", id)
	assertMatch("one", "renamedjob historicalcheckpoint", id)
	assertProgress("one", "historicalcheckpoint", id, "earlier_progress", "2024-01-02T00:00:00Z")
	assertProgress("one", "nativekeyword", id, "progress", "")
	_, err = f.index.writer.Exec(`CREATE TRIGGER preserve_imported_jobs BEFORE DELETE ON sources WHEN OLD.source='job'
		BEGIN SELECT RAISE(ABORT,'unexpected replay rebuild'); END`)
	f.must(err)
	replayed := importJob("one", 700, 2, "new", "Newjob", "historicalcheckpoint", true)
	if replayed != id {
		t.Fatal("replayed import changed native identity")
	}
	f.must(f.index.follow(t.Context()))
	assertMatch("one", "renamedjob nativekeyword", id)
	assertMatch("one", "renamedjob historicalcheckpoint", id)
	assertProgress("one", "historicalcheckpoint", id, "earlier_progress", "2024-01-02T00:00:00Z")
	assertProgress("one", "nativekeyword", id, "progress", "")
}
