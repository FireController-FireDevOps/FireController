package opvars

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvarsmodel"
)

func TestCurrentVariableSeekPreservesLatestAndAdmission(t *testing.T) {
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
	insert("here", "settings.:fixture", 1, "typed")
	for i := 1; i <= 2048; i++ {
		insert("here", "color", i, "old")
	}
	insert("here", "color", 2049, nil)
	// A separate population of retired keys must not appear or consume live
	// admission capacity. This asserts results, not a bound on distinct-key work.
	for i := 0; i < 96; i++ {
		key := fmt.Sprintf("retired-%03d", i)
		insert("here", key, 1, "old")
		insert("here", key, 2, nil)
	}
	insert("here", "zebra", 1, "z")
	got, err := Effective(ctx, tx, "here")
	if err != nil || len(got) != 2 || got[0].Key != "color" || got[0].Value != "instance" || got[0].Scope != opvarsmodel.ScopeInstance || got[1].Key != "zebra" {
		t.Fatalf("latest unset did not fall back or scopes leaked: %+v, %v", got, err)
	}
	instance, overrides, err := current(ctx, tx, "here", "color", false)
	if err != nil || instance["color"].Value != "instance" || overrides["color"].Revision != 2049 || overrides["color"].Set {
		t.Fatalf("single-key lookup lost the latest unset: %+v, %+v, %v", instance, overrides, err)
	}
	if got, err := Effective(ctx, tx, ""); err != nil || len(got) != 1 || got[0].Value != "instance" {
		t.Fatalf("instance-only scope: %+v, %v", got, err)
	}
	for i := 1; i < opvarsmodel.MaxKeys-1; i++ {
		insert("here", fmt.Sprintf("key%d", i), 1, "live")
	}
	value := "new"
	if _, err := writeValue(ctx, tx, "here", "fresh", "fixture", writeRequest{Key: "fresh", Scope: opvarsmodel.ScopeProject, Value: &value}); err != nil {
		t.Fatalf("old revisions, unset or typed entries charged quota: %v", err)
	}
	_, err = writeValue(ctx, tx, "here", "extra", "fixture", writeRequest{Key: "extra", Scope: opvarsmodel.ScopeProject, Value: &value})
	var refusal *core.Error
	if !errors.As(err, &refusal) || refusal.Code != "operator_variable_limit" {
		t.Fatalf("live key limit not enforced: %v", err)
	}

	for _, query := range []struct {
		name, sql string
		args      []any
	}{
		{"effective", currentScopes + currentKeys + currentColumns + currentRows + ` AND h.key NOT GLOB 'settings.*' AND h.value IS NOT NULL`, []any{"", "here"}},
		{"detail", currentScopes + currentKey + currentColumns + currentRows, []any{"", "here", "color"}},
		{"quota", currentCountQuery, []any{"here", "here"}},
	} {
		t.Run(query.name, func(t *testing.T) {
			rows, err := tx.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query.sql, query.args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			keySeek, latestSeek, rowSeek := false, false, false
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				t.Log(detail)
				keySeek = keySeek || strings.Contains(detail, "SEARCH k USING COVERING INDEX") && strings.Contains(detail, "project_id=? AND key>?")
				latestSeek = latestSeek || strings.Contains(detail, "SEARCH m USING COVERING INDEX") && strings.Contains(detail, "project_id=? AND key=?")
				rowSeek = rowSeek || strings.Contains(detail, "SEARCH h USING INDEX") && strings.Contains(detail, "project_id=? AND key=? AND revision=?")
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !latestSeek || (query.name != "quota" && !rowSeek) || (query.name != "detail" && !keySeek) {
				t.Fatal("current-value query no longer seeks directly by key/revision")
			}
		})
	}
}
