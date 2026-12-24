package projectmap

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestHistoryContinuationUsesRevisionIndexRange(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err = jobs.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if err = EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	for name, queryFor := range map[string]func(string, string, int64, int) (string, []any){
		"entry": entryHistoryQuery, "association": associationHistoryQuery,
	} {
		t.Run(name, func(t *testing.T) {
			// Explain the exact construction used by the HTTP handler, against
			// the installed domain schema. A continuation must seek below its
			// cursor rather than visit all newer rows in the scoped history.
			query, args := queryFor("project", "record", 50, 26)
			rows, err := store.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plans []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plans = append(plans, detail)
			}
			if err = rows.Err(); err != nil {
				t.Fatal(err)
			}
			plan := strings.Join(plans, "\n")
			t.Log(plan)
			if !strings.Contains(plan, "revision<?") || strings.Contains(plan, "USE TEMP B-TREE") {
				t.Fatalf("history continuation lacks a revision index range: %s", plan)
			}
		})
	}
}

func TestImportRecordSQLProjectionBoundsStoredBytesBeforeDecoding(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	// Only the SQL projection is under test. Keep rows even when their JSON
	// is deliberately out of bounds, and compare each exact read path.
	if _, err = db.ExecContext(ctx, `
	CREATE TABLE project_map_import_sources(project_id TEXT,source_key TEXT,revision INTEGER,record_json TEXT,PRIMARY KEY(project_id,source_key));
	CREATE TABLE project_map_import_history(project_id TEXT,source_key TEXT,revision INTEGER,record_json TEXT,actor_id TEXT,worker_id TEXT,created_at TEXT,PRIMARY KEY(project_id,source_key,revision));`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	wantRecord, err := decodeImportRecord(prePositionImportRecord)
	if err != nil {
		t.Fatal(err)
	}
	inBound := prePositionImportRecord
	oversized := `{"value":"` + strings.Repeat("界", MaxImportRecordBytes/3) + `"}`
	if len(oversized) <= MaxImportRecordBytes || utf8.RuneCountInString(oversized) >= MaxImportRecordBytes {
		t.Fatal("fixture does not distinguish SQL byte and character lengths")
	}
	for _, tc := range []struct {
		source, body string
		inBounds     bool
	}{{wantRecord.SourceKey, inBound, true}, {"wide", oversized, false}} {
		if _, err = tx.ExecContext(ctx, `INSERT INTO project_map_import_sources VALUES('project',?,1,?)`, tc.source, tc.body); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO project_map_import_history VALUES('project',?,1,?,?,?,?)`, tc.source, tc.body, wantRecord.ActorID, wantRecord.WorkerID, wantRecord.CreatedAt); err != nil {
			t.Fatal(err)
		}
		for _, revision := range []int64{0, 1} {
			var rowRevision int64
			var raw, actor, worker, at sql.NullString
			err = importRecordRow(ctx, tx, "project", tc.source, revision).Scan(&rowRevision, &raw, &actor, &worker, &at)
			if err != nil || rowRevision != 1 || raw.Valid != tc.inBounds || (raw.Valid && raw.String != tc.body) {
				t.Fatalf("source %s revision %d: SQL returned %d bytes, non-null %v: %v", tc.source, revision, len(raw.String), raw.Valid, err)
			}
		}
	}
	// A missing current pointer with historical records is storage damage,
	// but the explicitly requested retained revision still reads its row.
	if _, err = tx.ExecContext(ctx, `DELETE FROM project_map_import_sources WHERE source_key=?`, wantRecord.SourceKey); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key      string
		revision int64
		want     string
	}{{wantRecord.SourceKey, 0, "storage_unavailable"}, {"missing", 0, "not_found"}, {wantRecord.SourceKey, 2, "not_found"}} {
		_, err := readImportRecord(ctx, tx, "project", tc.key, tc.revision)
		var failure *core.Error
		if !errors.As(err, &failure) || failure.Code != tc.want {
			t.Fatalf("source %s revision %d got %v, want %s", tc.key, tc.revision, err, tc.want)
		}
	}
	captured, err := readImportRecord(ctx, tx, "project", wantRecord.SourceKey, 1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(captured)
	if err != nil || string(got) != inBound {
		t.Fatal("exact historical record changed after removing its current pointer", err)
	}
}

// Recording the actual batched-reader queries rather than duplicate SQL lets
// the test detect a future planner regression in any of its join shapes.
type importPlanExplainReader struct {
	*sql.DB
	t     *testing.T
	plans []string
}

func (q *importPlanExplainReader) explain(ctx context.Context, query string, args ...any) {
	q.t.Helper()
	rows, err := q.DB.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		q.t.Fatal(err)
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
			q.t.Fatal(err)
		}
		parts = append(parts, detail)
	}
	if err = rows.Err(); err != nil {
		q.t.Fatal(err)
	}
	q.plans = append(q.plans, strings.Join(parts, "; "))
}
func (q *importPlanExplainReader) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.explain(ctx, query, args...)
	return q.DB.QueryContext(ctx, query, args...)
}
func (q *importPlanExplainReader) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	q.explain(ctx, query, args...)
	return q.DB.QueryRowContext(ctx, query, args...)
}

func TestBatchedImportFactsSeekRequestedKeysWithoutStatistics(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = jobs.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err = EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	db := store.DB()
	db.SetMaxOpenConns(1)
	exec := func(s string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, s, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Use the actual installed schema, many retained rows, and deliberately no
	// ANALYZE: SQLite is free to choose the wrong outer loop without statistics.
	exec(`INSERT INTO projects VALUES('p','Fixture',1,'owner/repo'),('other','Outside project',2,'owner/other');
 INSERT INTO project_map_import_sources VALUES('p','source',2,'{}'),('p','other-source',2,'{}'),('other','source',2,'{}');
 INSERT INTO project_map_import_history SELECT project_id,source_key,1,'actor','worker','{}','2026-01-01T00:00:00Z' FROM project_map_import_sources;
 INSERT INTO project_map_import_history SELECT project_id,source_key,2,'actor','worker','{}','2026-01-01T00:00:00Z' FROM project_map_import_sources;
 WITH RECURSIVE n(i) AS(SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<10000) INSERT INTO project_map_entries
 SELECT 'p','map_entry_'||printf('%032x',i),'workstream','Title','',0,2,'{}' FROM n;
 INSERT INTO project_map_entries VALUES('p','map_entry_ffffffffffffffffffffffffffffff01','workstream','Foreign source','',0,2,'{}'),('other','map_entry_ffffffffffffffffffffffffffffff02','workstream','Foreign project','',0,2,'{}');
 INSERT INTO project_map_entry_history SELECT project_id,id,1,'actor','{}','2026-01-01T00:00:00Z' FROM project_map_entries;
 INSERT INTO project_map_entry_history SELECT project_id,id,2,'actor','{}','2026-01-01T00:00:00Z' FROM project_map_entries;
 INSERT INTO project_map_import_items SELECT project_id,'source','item_'||id,id,2,2 FROM project_map_entries WHERE project_id='p' AND id NOT LIKE 'map_entry_ffff%';
 INSERT INTO project_map_import_items VALUES('p','other-source','missing','map_entry_ffffffffffffffffffffffffffffff01',2,2),('other','source','missing','map_entry_ffffffffffffffffffffffffffffff02',2,2);
 INSERT INTO project_map_import_identities SELECT project_id,source_key,item_key,entry_id FROM project_map_import_items;
 INSERT INTO project_map_import_approvals SELECT * FROM project_map_import_items;
 INSERT INTO project_map_import_membership SELECT project_id,source_key,item_key,entry_id,1 FROM project_map_import_items;
 INSERT INTO project_map_import_approval_history SELECT project_id,source_key,item_key,1,entry_id,1 FROM project_map_import_items;
 INSERT INTO project_map_import_approval_history SELECT project_id,source_key,item_key,2,entry_id,2 FROM project_map_import_items;`)
	id := "map_entry_00000000000000000000000000000001"
	key := "item_" + id
	badID := "map_entry_00000000000000000000000000000002"
	badKey := "item_" + badID
	stamp := "2026-01-01T00:00:00Z"
	wantEntry := entry(Editable{Kind: "workstream", Title: "Title", Phases: []Phase{}, Links: []Link{}}, "p", id, 2, stamp, stamp)
	encoded, err := json.Marshal(wantEntry)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE project_map_entries SET state_json=? WHERE project_id='p' AND id=?`, string(encoded), id)
	exec(`UPDATE project_map_entry_history SET state_json=? WHERE project_id='p' AND entry_id=? AND revision=2`, string(encoded), id)
	q := &importPlanExplainReader{DB: db, t: t}
	doc := ImportDocument{Source: ImportSource{Key: "source"}, Entries: []ImportItem{{SourceKey: key}, {SourceKey: badKey}, {SourceKey: "missing"}}}
	facts, err := loadImportPlanFacts(ctx, q, "p", doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []map[string]ImportMapping{facts.mappings, facts.approvals, facts.history} {
		value, found, err := facts.mapping(m, key)
		if len(m) != 2 || err != nil || !found || value.EntryID != id || value.EntryRevision != 2 || value.SourceRevision != 2 {
			t.Fatalf("unexpected mapping inventory: %+v", m)
		}
		if _, found, err = facts.mapping(m, "missing"); err != nil || found {
			t.Fatalf("foreign mapping returned: %v %v", found, err)
		}
	}
	identity, found, err := facts.identity(key)
	if err != nil || !found || identity != id || len(facts.identities) != 2 {
		t.Fatalf("unexpected identity: %s %v %v", identity, found, err)
	}
	member, revision, found, err := facts.membership(key)
	if err != nil || !found || member != id || revision != 1 || len(facts.members) != 2 {
		t.Fatalf("unexpected membership: %s %d %v %v", member, revision, found, err)
	}
	got, err := facts.entry("p", id)
	if err != nil || got.ID != id || got.Revision != 2 || len(facts.entries) != 2 {
		t.Fatalf("unexpected current entry: %+v %v", got, err)
	}
	rev, err := facts.revision("p", id, 2)
	if err != nil || rev.State.ID != id || rev.ActorID != "actor" || len(facts.revisions) != 2 {
		t.Fatalf("unexpected history: %+v %v", rev, err)
	}
	if _, err = facts.entry("p", badID); err == nil {
		t.Fatal("malformed requested entry accepted")
	}
	if _, err = facts.revision("p", badID, 2); err == nil {
		t.Fatal("malformed requested revision accepted")
	}
	if len(q.plans) != 7 {
		t.Fatalf("unexpected query count %d", len(q.plans))
	}
	assertSeek := func(plan, scan, search, keys string) {
		t.Helper()
		i, j := strings.Index(plan, scan), strings.Index(plan, search)
		if i < 0 || j <= i || !strings.Contains(plan[j:], keys) {
			t.Errorf("requested-key seek missing: %s", plan)
		}
	}
	for _, i := range []int{0, 1, 2, 3, 4} {
		assertSeek(q.plans[i], "SCAN j VIRTUAL TABLE", "SEARCH t USING INDEX", "(project_id=? AND source_key=? AND item_key=?")
	}
	assertSeek(q.plans[5], "SCAN j VIRTUAL TABLE", "SEARCH e USING INDEX", "(project_id=? AND id=?)")
	assertSeek(q.plans[6], "SCAN j VIRTUAL TABLE", "SEARCH h USING INDEX", "(project_id=? AND entry_id=? AND revision=?)")
}
