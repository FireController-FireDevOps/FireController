package jobs_test

import (
	"database/sql"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestChangesListEachNoteOnTheDayItWasWritten(t *testing.T) {
	a, project, token, worker, base := progressFixture(t)
	edit := func(key string, revision int64, fields map[string]any) client.JobReceipt {
		t.Helper()
		fields["expected_revision"] = revision
		r := a.callWorker("PATCH", base, token, worker, key, fields)
		progressOK(t, r, 200)
		var out client.JobReceipt
		decodeResponse(t, r, &out)
		return out
	}
	read := func() []jobs.Change {
		t.Helper()
		r := a.call("GET", "/api/v1/projects/"+project+"/changes", token, "", nil)
		progressOK(t, r, 200)
		var out jobs.Changes
		decodeResponse(t, r, &out)
		if out.ProjectID != project || out.Days != 14 || out.Items == nil {
			t.Fatalf("changes = %+v", out)
		}
		return out.Items
	}
	note := map[string]any{"title": "Backups finish sooner", "body": "They take 5 minutes instead of 50.", "size": "big"}

	if got := edit("first", 1, map[string]any{"what_changed": note}); got.Revision != 2 || got.Outcome != "updated" {
		t.Fatalf("note-only edit = %+v", got)
	}
	first := read()
	if len(first) != 1 || first[0].Title != note["title"] || first[0].Body != note["body"] {
		t.Fatalf("first = %+v", first)
	}
	// The same title corrects the text and keeps its date.
	fixed := map[string]any{"title": "Backups finish sooner", "body": "They take 6 minutes instead of 50."}
	edit("correct", 2, map[string]any{"what_changed": fixed})
	if got := edit("same", 3, map[string]any{"what_changed": fixed}); got.Outcome != "unchanged" || got.Revision != 3 {
		t.Fatalf("repeated note = %+v", got)
	}
	if items := read(); len(items) != 1 || items[0].At != first[0].At || items[0].Body != fixed["body"] {
		t.Fatalf("corrected = %+v, first = %+v", items, first)
	}
	if got := edit("first", 1, map[string]any{"what_changed": note}); got.Revision != 2 || got.Outcome != "updated" {
		t.Fatalf("same-key replay = %+v", got)
	}
	if got := read(); len(got) != 1 || got[0].Body != fixed["body"] {
		t.Fatalf("replayed stale note changed history = %+v", got)
	}
	if r := a.callWorker("PATCH", base, token, worker, "stale", map[string]any{"expected_revision": 1, "what_changed": note}); r.Code != 409 {
		t.Fatalf("stale new key = %d %s", r.Code, r.Body)
	}
	// A new title is a further change from the same job; the first one stays.
	edit("second", 3, map[string]any{"status": "completed", "result": map[string]any{"delivered": "Faster backups"}, "what_changed": map[string]any{"title": "Backups retry", "body": "A failed one runs again.", "size": "big"}})
	if items := read(); len(items) != 2 || items[0].Title != "Backups retry" || items[1].Body != fixed["body"] {
		t.Fatalf("second = %+v", items)
	}
	if s := summaryRead(t, a, base, token); s.Revision != 3 || s.JobRevision != 4 || s.Title != "Backups retry" {
		t.Fatalf("summary = %+v", s)
	}
	edit("withdraw", 4, map[string]any{"what_changed": map[string]any{"title": "", "body": ""}})
	if items := read(); len(items) != 0 {
		t.Fatalf("withdrawn notes listed: %+v", items)
	}

	for _, bad := range []map[string]any{{}, {"title": ""}, {"body": ""}, {"title": nil, "body": ""}, {"title": "", "body": nil}, {"title": "Only a title", "body": ""}, {"title": strings.Repeat("x", 241), "body": "Text"}} {
		if r := a.call("PATCH", base, token, "bad", map[string]any{"expected_revision": 5, "what_changed": bad}); r.Code != 400 {
			t.Fatalf("invalid note = %d %s", r.Code, r.Body)
		}
	}
	for _, days := range []string{"0", "31", "x"} {
		if r := a.call("GET", "/api/v1/projects/"+project+"/changes?days="+days, token, "", nil); r.Code != 400 {
			t.Fatalf("days=%s = %d", days, r.Code)
		}
	}
}

func TestChangesReconstructsManyDistinctTitlesAndResetsIndex(t *testing.T) {
	a, project, token, worker, path := progressFixture(t)
	base := "/api/v1/projects/" + project + "/jobs"
	firstJob := strings.TrimPrefix(path, base+"/")
	created := a.call("POST", base, token, "other-changes-job", map[string]any{"title": "other changes", "status": "active"})
	progressOK(t, created, 201)
	var receipt client.JobReceipt
	decodeResponse(t, created, &receipt)
	secondJob := receipt.ID
	const count = 20_000
	now := time.Now().UTC().Truncate(time.Second)
	old := now.AddDate(0, 0, -20).Format(time.RFC3339Nano)
	original := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	corrected := now.Add(-time.Hour).Format(time.RFC3339Nano)
	newest := now.Format(time.RFC3339Nano)
	insert := func(job string, rev int, title, body, at string) {
		t.Helper()
		_, err := a.store.DB().Exec(`INSERT INTO job_summary_history
			(project_id,job_id,revision,job_revision,title,body,actor_id,worker_id,created_at)
			VALUES(?,?,?,1,?,?,'synthetic-actor',?,?)`, project, job, rev, title, body, worker, at)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Seed retained rows, not 20,000 individual HTTP writes. The distinct
	// titles exercise the worst case of the previous repeated linear search.
	insert(firstJob, 1, "Old title", "Old prose", old)
	if _, err := a.store.DB().Exec(`WITH RECURSIVE seq(n) AS
		(SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<?)
		INSERT INTO job_summary_history
		(project_id,job_id,revision,job_revision,title,body,actor_id,worker_id,created_at)
		SELECT ?,?,n+1,1,printf('Note %05d',n),'original body','synthetic-actor',?,? FROM seq`,
		count, project, firstJob, worker, original); err != nil {
		t.Fatal(err)
	}
	insert(firstJob, count+2, "Note 00001", "corrected body", corrected)
	insert(firstJob, count+3, "Old title", "Old prose corrected today", corrected)
	insert(secondJob, 1, "Note 00001", "other old body", original)
	insert(secondJob, 2, "", "", corrected)
	insert(secondJob, 3, "Note 00001", "other new body", newest)
	upgradeChangeFixture(t, a, project)
	read := func() []jobs.Change {
		t.Helper()
		tx, err := a.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		got, err := jobs.ReadChanges(t.Context(), tx, project, now.AddDate(0, 0, -14))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	items := read()
	if len(items) != count+1 {
		t.Fatalf("got %d changes, want %d", len(items), count+1)
	}
	if got := items[0]; got.JobID != secondJob || got.Title != "Note 00001" || got.Body != "other new body" || got.At != newest || got.AtIsLatestPossibleStart {
		t.Fatalf("other job's cleared/re-added title: %+v", got)
	}
	if got := items[1]; got.JobID != firstJob || got.Title != "Note 00001" || got.Body != "corrected body" || got.At != original || got.AtIsLatestPossibleStart {
		t.Fatalf("correction must retain original date: %+v", got)
	}
	if got := items[len(items)-1]; got.JobID != firstJob || got.Title != "Note 20000" || got.Body != "original body" || got.At != original || got.AtIsLatestPossibleStart {
		t.Fatalf("equal-time ordering changed: %+v", got)
	}
	// The public response remains bounded after reconstruction. Sizes are only
	// for clients that ask.
	first, last := items[0], items[299]
	first.Size, last.Size = "", ""
	r := a.call("GET", "/api/v1/projects/"+project+"/changes", token, "", nil)
	progressOK(t, r, 200)
	var out jobs.Changes
	decodeResponse(t, r, &out)
	if len(out.Items) != 300 || !out.Truncated || out.Items[0] != first || out.Items[299] != last {
		t.Fatalf("unexpected bounded response: %d changes, truncated=%v", len(out.Items), out.Truncated)
	}
	// Clearing a large set must also reset the map so a formerly used title
	// is a new note, not a correction at an index of withdrawn history.
	insert(firstJob, count+4, "", "", newest)
	insert(firstJob, count+5, "Note 20000", "newly authored", newest)
	upgradeChangeFixture(t, a, project)
	items = read()
	if len(items) != 2 {
		t.Fatalf("clear and re-add kept %d notes", len(items))
	}
	byJob := make(map[string]jobs.Change)
	for _, item := range items {
		byJob[item.JobID] = item
	}
	if got := byJob[firstJob]; got.Title != "Note 20000" || got.Body != "newly authored" || got.At != newest || got.AtIsLatestPossibleStart {
		t.Fatalf("re-added first job note: %+v", got)
	}
	if got := byJob[secondJob]; got.Title != "Note 00001" || got.Body != "other new body" || got.At != newest || got.AtIsLatestPossibleStart {
		t.Fatalf("clearing first job changed other job: %+v", got)
	}
}

func TestChangesRetainedRevisionGapCannotJoinClearedTitle(t *testing.T) {
	a, project, _, worker, path := progressFixture(t)
	job := strings.TrimPrefix(path, "/api/v1/projects/"+project+"/jobs/")
	now := time.Now().UTC().Truncate(time.Second)
	old := now.AddDate(0, 0, -40).Format(time.RFC3339Nano)
	newlyWritten := now.Add(-time.Hour).Format(time.RFC3339Nano)
	corrected := now.Format(time.RFC3339Nano)
	// Retention can keep revision 1 and the latest 20 revisions while deleting
	// a clear at revision 2. A formerly used title must not become an edit
	// of the retained pre-gap note and inherit its old, out-of-window date.
	for _, row := range []struct {
		rev             int
		title, body, at string
	}{
		{1, "Repeated title", "Before withdrawal", old},
		{2, "", "", old},
		{3, "Repeated title", "New note", newlyWritten},
		{4, "Repeated title", "Corrected new note", corrected},
	} {
		if _, err := a.store.DB().Exec(`INSERT INTO job_summary_history
			(project_id,job_id,revision,job_revision,title,body,actor_id,worker_id,created_at)
			VALUES(?,?,?,1,?,?,'synthetic-actor',?,?)`,
			project, job, row.rev, row.title, row.body, worker, row.at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.store.DB().Exec("DELETE FROM job_summary_history WHERE project_id=? AND job_id=? AND revision=2", project, job); err != nil {
		t.Fatal(err)
	}
	upgradeChangeFixture(t, a, project)
	tx, err := a.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	items, err := jobs.ReadChanges(t.Context(), tx, project, now.AddDate(0, 0, -14))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].JobID != job || items[0].Title != "Repeated title" ||
		items[0].Body != "Corrected new note" || items[0].At != newlyWritten || !items[0].AtIsLatestPossibleStart {
		t.Fatalf("noncontiguous retained title was lost or incorrectly dated: %+v", items)
	}
}

// These take jobs v24's columns off again. A column goes before the ones its own
// check reads.
const (
	dropFinishClosing = `ALTER TABLE job_finish DROP COLUMN no_change; ALTER TABLE job_finish DROP COLUMN dropped_at; ALTER TABLE job_finish DROP COLUMN dropped_by;
	ALTER TABLE job_finish DROP COLUMN replaced_by; ALTER TABLE job_finish DROP COLUMN drop_note; ALTER TABLE job_finish DROP COLUMN drop_reason; ALTER TABLE job_finish DROP COLUMN closed_as`
	dropChangeSize = `ALTER TABLE job_change_entries DROP COLUMN size`
)

// Seed an actual v20 database shape, then invoke the actual exclusive upgrade.
// This is test fixture setup only; runtime changes never reconstruct history.
func upgradeChangeFixture(t *testing.T, a *testAPI, project string) {
	t.Helper()
	if _, err := a.store.DB().Exec(oldProjectUsersTableSQL+`;
	DROP TABLE job_visitors;
	DROP TABLE reply_pushes;
	DROP TABLE job_files;
	DROP TABLE job_requesters;
	`+dropFinishClosing+`;
	DROP TABLE job_change_entries;
	DELETE FROM job_summaries WHERE project_id=?;
	INSERT INTO job_summaries(project_id,job_id,revision,job_revision,title,body,actor_id,worker_id,created_at)
	SELECT project_id,job_id,revision,job_revision,title,body,actor_id,worker_id,created_at
	FROM job_summary_history h WHERE h.project_id=? AND h.revision=(SELECT max(x.revision) FROM job_summary_history x WHERE x.project_id=h.project_id AND x.job_id=h.job_id);
	UPDATE metadata SET value='20' WHERE key='schema:jobs'`, project, project); err != nil {
		t.Fatal(err)
	}
	if err := jobs.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
}

func TestProjectHeadlines(t *testing.T) {
	a, project, token, worker, base := progressFixture(t)
	for i, title := range []string{"First", "Second", "Third", "Fourth", "Small"} {
		note := map[string]any{"title": title, "size": "big", "body": "Body is only on the Changes page."}
		if title == "Small" {
			note = map[string]any{"title": title, "size": "small"}
		}
		progressOK(t, a.callWorker("PATCH", base, token, worker, "add-"+title, map[string]any{"expected_revision": i + 1, "what_changed": note}), 200)
	}
	path := "/api/v1/projects/" + project + "/changes"
	read := func(query string) jobs.Changes {
		t.Helper()
		r := a.call("GET", path+query, token, "", nil)
		progressOK(t, r, 200)
		var out jobs.Changes
		decodeResponse(t, r, &out)
		return out
	}
	full, head := read(""), read("?view=headlines")
	if len(full.Items) != 5 || len(head.Items) != 3 || head.Truncated {
		t.Fatal(full, head)
	}
	for i, item := range head.Items {
		want := full.Items[i+1]
		if want.Body == "" {
			t.Fatal("full digest lost a body")
		}
		want.Body = ""
		if item != want {
			t.Fatal(item, want)
		}
	}
	progressOK(t, a.call("GET", path+"?view=other", token, "", nil), 400)
}

// Opt in alongside the browser measurements in tools/pageshot. Include
// authorization, query, assembly and serialization in both samples.
func TestWebsiteTrafficDigestCost(t *testing.T) {
	if os.Getenv("FC_TRAFFIC_COST") != "1" {
		t.Skip("set FC_TRAFFIC_COST=1")
	}
	a, project, token, worker, base := progressFixture(t)
	for i := range 53 {
		title := fmt.Sprintf("Example change %d", i+1)
		note := map[string]any{"title": title, "size": "big", "body": strings.Repeat("Description of this change. ", 10)}
		progressOK(t, a.callWorker("PATCH", base, token, worker, fmt.Sprintf("cost-%d", i), map[string]any{"expected_revision": i + 1, "what_changed": note}), 200)
	}
	path := "/api/v1/projects/" + project + "/changes"
	for _, suffix := range []string{"", "?view=headlines"} {
		read := func() *httptest.ResponseRecorder {
			return a.call("GET", path+suffix, token, "", nil)
		}
		sample := read()
		if sample.Code != 200 {
			t.Fatal(sample.Code, sample.Body.String())
		}
		result := testing.Benchmark(func(b *testing.B) {
			for b.Loop() {
				if read().Code != 200 {
					b.Fatal("read failed")
				}
			}
		})
		t.Logf("%q %d bytes %s %s", suffix, sample.Body.Len(), result.String(), result.MemString())
	}
}
