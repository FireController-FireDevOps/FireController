package coordimport

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestSnapshotMessageMappingPageSeeksCompositeKey(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	check := func(table, query string) {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, "project", "source", "middle")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var rangeSeek bool
		for rows.Next() {
			var id, parent, aux int
			var detail string
			if err := rows.Scan(&id, &parent, &aux, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(detail, "SCAN "+table) || strings.Contains(detail, "TEMP B-TREE") {
				t.Fatalf("%s page rescans or sorts: %s", table, detail)
			}
			rangeSeek = rangeSeek || strings.HasPrefix(detail, "SEARCH "+table) &&
				strings.Contains(detail, "(project_id,source,source_key)>")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !rangeSeek {
			t.Fatal(table, "page did not seek all three cursor components")
		}
	}
	check("coordination_import_messages", snapshotMessageMappingPageSQL)
	check("coordination_import_records", snapshotJobMappingPageSQL)
}

func TestSnapshotMessageMappingPagePreservesBinaryCursorBoundaries(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// Only the row projection and the production BINARY composite key are
	// needed to test cursor semantics, without unrelated native graph rows.
	if _, err := db.ExecContext(ctx, `CREATE TABLE coordination_import_messages (
		project_id TEXT NOT NULL, source TEXT NOT NULL, source_key TEXT NOT NULL, import_revision INTEGER NOT NULL,
		source_sha256 TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY(project_id,source,source_key))`); err != nil {
		t.Fatal(err)
	}
	type key [3]string
	want := []key{
		{"p", "s", "Colon:Pipe|Slash/"},
		{"p", "s", "colon:pipe|slash/"},
		{"p", "s", "é"},
		{"p", "s", "世界"},
		{"p", "s", "🐇"},
		{"P", "s", "lower"},
		{"p", "s:|", "repeat"},
		{"p:|", "s", "repeat"},
		{"é", "s", "repeat"},
	}
	for i := 0; i < 55; i++ {
		want = append(want, key{"p", "s", fmt.Sprintf("repeat:%03d", i)})
	}
	for i := len(want) - 1; i >= 0; i-- {
		k := want[i]
		if _, err := db.ExecContext(ctx, "INSERT INTO coordination_import_messages VALUES (?,?,?,?,?,?)",
			k[0], k[1], k[2], 1, strings.Repeat("a", 64), "2026-12-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	slices.SortFunc(want, func(a, b key) int {
		for i := range a {
			if cmp := strings.Compare(a[i], b[i]); cmp != 0 {
				return cmp
			}
		}
		return 0
	})
	read := func(cursor key) []key {
		t.Helper()
		rows, err := db.QueryContext(ctx, snapshotMessageMappingPageSQL, cursor[0], cursor[1], cursor[2])
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []key
		for rows.Next() {
			var k key
			var revision int64
			var hash, created string
			if err := rows.Scan(&k[0], &k[1], &k[2], &revision, &hash, &created); err != nil {
				t.Fatal(err)
			}
			if revision != 1 || hash != strings.Repeat("a", 64) || created != "2026-12-01T00:00:00Z" {
				t.Fatal("message page changed the selected projection")
			}
			got = append(got, k)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	cursor := key{}
	for i := 0; i < len(want); i += 25 {
		end := min(i+25, len(want))
		if got := read(cursor); !slices.Equal(got, want[i:end]) {
			t.Fatalf("page at %v: got %v want %v", cursor, got, want[i:end])
		}
		cursor = want[end-1]
	}
	if got := read(cursor); len(got) != 0 {
		t.Fatalf("final strict cursor returned %v", got)
	}
}
