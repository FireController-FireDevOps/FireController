package reviewexec

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestAutomaticFindingRoutesBasisUsesBothEndpointsInIDOrder(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `CREATE TABLE review_finding_routes (
		id TEXT PRIMARY KEY, project_id TEXT NOT NULL, source_pull_number INTEGER NOT NULL,
		target_pull_number INTEGER NOT NULL, revision INTEGER NOT NULL, state TEXT NOT NULL,
		disposition TEXT NOT NULL, has_fix INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{core.ReviewFindingRouteBasisSourceIndexSQL, core.ReviewFindingRouteBasisTargetIndexSQL} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	// Include source-only, target-only and self routes, unrelated routes in
	// both projects, old route states, and enough matching rows to test LIMIT.
	if _, err := db.ExecContext(ctx, `INSERT INTO review_finding_routes VALUES
		('a','p',42,99,1,'active','accepted',1),
		('b','p',99,42,2,'superseded','routed',0),
		('c','p',42,42,3,'active','unadjudicated',0),
		('d','p',1,3,4,'active','accepted',1),
		('e','other',42,42,5,'active','accepted',1);
		WITH RECURSIVE numbers(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM numbers WHERE n<10100)
		INSERT INTO review_finding_routes SELECT printf('tail%05d',n),'p',
		CASE WHEN n%2=0 THEN 42 ELSE 99 END,
		CASE WHEN n%2=0 THEN 99 ELSE 42 END,n,'active','unadjudicated',0 FROM numbers`); err != nil {
		t.Fatal(err)
	}
	const original = `SELECT id,revision,state,disposition,has_fix FROM review_finding_routes WHERE project_id=? AND (source_pull_number=? OR target_pull_number=?) ORDER BY id LIMIT 10001`
	read := func(query string, args ...any) []string {
		t.Helper()
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id, state, disposition string
			var revision, fixed int
			if err := rows.Scan(&id, &revision, &state, &disposition, &fixed); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprintf("%s/%d/%s/%s/%d", id, revision, state, disposition, fixed))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := read(automaticFindingRoutesBasisQuery, "p", 42)
	want := read(original, "p", 42, 42)
	if len(got) != 10001 || !slices.Equal(got, want) {
		t.Fatal("changed the bounded, ordered route fact rows")
	}
	if !slices.Equal(got[:3], []string{"a/1/active/accepted/1", "b/2/superseded/routed/0", "c/3/active/unadjudicated/0"}) {
		t.Fatal("missing source, target or exact once-only self route", got[:3])
	}
	for _, test := range []struct {
		project string
		pull    int
	}{
		{"p", 1}, {"p", 3}, {"other", 42}, {"empty", 42},
	} {
		if !slices.Equal(read(automaticFindingRoutesBasisQuery, test.project, test.pull), read(original, test.project, test.pull, test.pull)) {
			t.Fatal("changed endpoint or project scope", test)
		}
	}
	rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+automaticFindingRoutesBasisQuery, "p", 42)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"review_finding_routes_basis_source (project_id=? AND source_pull_number=?)",
		"review_finding_routes_basis_target (project_id=? AND target_pull_number=?)",
	} {
		if !strings.Contains(plan.String(), want) {
			t.Fatalf("missing selected endpoint index %q:\n%s", want, plan.String())
		}
	}
	if strings.Contains(plan.String(), "TEMP B-TREE") {
		t.Fatal("query sorts retained routes instead of merging ordered endpoint reads", plan.String())
	}
}
