package main

import (
	"bytes"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

// The review_scheduling 3 to 6 steps add the CI pass and record fix tables
// exactly as the baseline creates them, and keep the rows already there.
func TestMigrateAddsReviewSchedulingTables(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"migrate", "--data-dir", dir, "--validate-source"}, &stdout, &stderr); code != 0 {
		t.Fatalf("migrate code %d: %s", code, stderr.String())
	}
	path := filepath.Join(dir, "firecontroller.sqlite")
	schema := func(db *sql.DB) string {
		t.Helper()
		var text string
		if err := db.QueryRow(`SELECT group_concat(sql,char(10)) FROM (SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL AND tbl_name IN ('review_merge_ci_passes','review_ci_gate_only_failures','review_record_fixes') ORDER BY name)`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	baseline := schema(db)
	if _, err := db.Exec(`DROP TABLE review_merge_ci_passes; DROP TABLE review_ci_gate_only_failures;
		DROP TABLE review_record_fixes;
		UPDATE metadata SET value='3' WHERE key='schema:review_scheduling';
		INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Fixture',1,'example/fixture')`); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := db.QueryRow(`SELECT count(*) FROM projects`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	db.Close()
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"migrate", "--data-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("upgrade code %d: %s", code, stderr.String())
	}
	if db, err = sql.Open("sqlite", path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := schema(db); got != baseline {
		t.Fatalf("upgraded table differs from the baseline:\n%s\n%s", got, baseline)
	}
	var version string
	var after, rows int
	if err := db.QueryRow(`SELECT (SELECT value FROM metadata WHERE key='schema:review_scheduling'),(SELECT count(*) FROM projects),(SELECT count(*) FROM review_merge_ci_passes)+(SELECT count(*) FROM review_record_fixes)`).Scan(&version, &after, &rows); err != nil {
		t.Fatal(err)
	}
	if version != "6" || after != before || rows != 0 {
		t.Fatalf("review_scheduling v%s, projects %d->%d, new rows %d", version, before, after, rows)
	}
}
