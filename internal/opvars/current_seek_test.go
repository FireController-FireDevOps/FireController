package opvars

import (
	"os"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestCurrentSeeksTheLatestRevisionOfEachScope(t *testing.T) {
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
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const at = "2026-12-19T07:00:00Z"
	insert := func(project, key string, rev int, value any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, `INSERT INTO operator_variable_history(project_id,key,revision,value,actor_id,created_at) VALUES(?,?,?,?,?,?)`, project, key, rev, value, "fixture", at); err != nil {
			t.Fatal(err)
		}
	}
	insert("", "color", 1, "instance")
	insert("other", "color", 1, "unrelated")
	for i := 1; i <= 2048; i++ {
		insert("here", "color", i, "old")
	}
	insert("here", "color", 2049, nil)
	instance, override, err := current(ctx, tx, "here", "color")
	if err != nil || instance.Value != "instance" || instance.Revision != 1 || override.Set || override.Revision != 2049 {
		t.Fatalf("lost the latest reset or leaked a scope: %+v, %+v, %v", instance, override, err)
	}
	instance, override, err = current(ctx, tx, "here", "missing")
	if err != nil || instance.Revision != 0 || override.Revision != 0 {
		t.Fatalf("unwritten key: %+v, %+v, %v", instance, override, err)
	}
	rows, err := tx.QueryContext(ctx, "EXPLAIN QUERY PLAN "+currentQuery, "", "here", "color")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	latestSeek, rowSeek := false, false
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		t.Log(detail)
		latestSeek = latestSeek || strings.Contains(detail, "SEARCH m USING COVERING INDEX") && strings.Contains(detail, "project_id=? AND key=?")
		rowSeek = rowSeek || strings.Contains(detail, "SEARCH h USING INDEX") && strings.Contains(detail, "project_id=? AND key=? AND revision=?")
	}
	if err := rows.Err(); err != nil || !latestSeek || !rowSeek {
		t.Fatal("current-value query no longer seeks directly by key/revision", err)
	}
}
