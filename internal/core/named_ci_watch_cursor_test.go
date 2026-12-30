package core

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNamedCIWatchPendingCursor(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.writer.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Project',1,'org/repo')`)
	exec(`INSERT INTO workers(project_id,id,name) VALUES('p','w','Worker')`)
	exec(`INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES('c','principal','synthetic',0,0)`)
	id := func(n int) string { return fmt.Sprintf("ci_watch_%032x", n) }
	seed := func(n int, instance string, t time.Time, settled any) {
		exec(`INSERT INTO named_ci_watches VALUES(?,?,'p','w','c','{}',?,?)`, id(n), instance, ReceiptTimestamp(t), settled)
	}
	current := store.instanceID
	seed(1, current, now, nil) // Boundary is expired.
	seed(2, current, now.Add(time.Minute), nil)
	seed(3, current, now.Add(time.Minute), nil)
	seed(4, current, now.Add(2*time.Minute), nil)
	seed(5, "previous-instance", now.Add(time.Minute), nil)
	seed(6, current, now.Add(time.Minute), ReceiptTimestamp(now))
	for i := 0; i < 80; i++ {
		seed(100+i, current, now.Add(-time.Hour), nil)
	}
	tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	page := func(at time.Time, c NamedCIWatchCursor, limit int, want ...string) NamedCIWatchCursor {
		t.Helper()
		ids, next, err := pendingNamedCIWatchPage(ctx, tx, current, at, c, limit)
		if err != nil || len(ids) != len(want) || len(ids) > 0 && !reflect.DeepEqual(ids, want) {
			t.Fatalf("page: got %v, %v; want %v", ids, err, want)
		}
		return next
	}
	var origin NamedCIWatchCursor
	first := page(now, origin, 2, id(2), id(3))
	next := page(now, first, 2, id(4))
	if wrapped := page(now, next, 2, id(2), id(3)); wrapped != first {
		t.Fatal("wrap differs from stable first page")
	}
	page(now.Add(90*time.Second), first, 2, id(4))
	if empty := page(now.Add(3*time.Minute), next, 2); empty != origin {
		t.Fatal("empty scan did not reset")
	}
	for _, limit := range []int{0, namedCIWatchPageLimit + 1} {
		if _, _, err := pendingNamedCIWatchPage(ctx, tx, current, now, origin, limit); err == nil {
			t.Fatal("unbounded scan accepted")
		}
	}
	invalid := NamedCIWatchCursor{expiresAt: ReceiptTimestamp(now), id: "bad"}
	if _, _, err := pendingNamedCIWatchPage(ctx, tx, current, now, invalid, 1); err == nil {
		t.Fatal("invalid cursor accepted")
	}
	rows, err := tx.QueryContext(ctx, "EXPLAIN QUERY PLAN "+namedCIWatchPendingQuery, current, ReceiptTimestamp(now), first.expiresAt, first.id, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var detail string
		var a, b, c int
		if err = rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	detail := strings.Join(plan, "; ")
	if !strings.Contains(detail, "SEARCH named_ci_watches USING INDEX named_ci_watch_pending") || strings.Contains(detail, "TEMP B-TREE") {
		t.Fatalf("unbounded scan plan: %s", detail)
	}
}

func TestNamedCIWatchSnapshotSchemaCompatibility(t *testing.T) {
	cases := []struct {
		name       string
		changes    []string
		compatible bool
	}{
		{"full current", nil, true},
		{"old canonical", []string{"DROP TABLE named_ci_watches"}, true},
		{"partial", []string{"DROP INDEX named_ci_watch_pending"}, false},
		{"corrupt", []string{"DROP INDEX named_ci_watch_pending", "CREATE INDEX named_ci_watch_pending ON named_ci_watches(instance_id,id,expires_at) WHERE settled_at IS NULL"}, false},
		{"old with lookalike", []string{"DROP TABLE named_ci_watches", "CREATE INDEX named_ci_watch_pending ON projects(id)"}, false},
		{"unknown schema when watch absent", []string{"DROP TABLE named_ci_watches", "CREATE TABLE unexpected(id TEXT)"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			for _, sql := range append(append([]string{}, baselineSchema...), tc.changes...) {
				if _, err = db.ExecContext(t.Context(), sql); err != nil {
					t.Fatal(err)
				}
			}
			ok, err := MatchesBaselineSchema(t.Context(), db)
			if err != nil || ok != tc.compatible {
				t.Fatalf("match %v, %v, want %v", ok, err, tc.compatible)
			}
		})
	}
}
