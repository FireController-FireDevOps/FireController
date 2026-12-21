package retention

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// A read-only model of the retained membership selector. This benchmark never
// starts a retention pass or deletes history. Match the snapshot_end index
// from the supported schema; rowid is the implicit last index column.
const membershipSelectorFixture = `SELECT rowid,end_revision FROM fixture_members
 WHERE project_id=? AND end_revision IS NOT NULL AND end_revision<=?`

func selectorFixture(b testing.TB, rows int) *sql.DB {
	b.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		b.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	b.Cleanup(func() { _ = db.Close() })
	for _, statement := range []string{
		`CREATE TABLE fixture_members (project_id TEXT NOT NULL, end_revision INTEGER)`,
		`CREATE INDEX fixture_members_snapshot_end ON fixture_members(project_id,end_revision)`,
		`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?)
		 INSERT INTO fixture_members(project_id,end_revision)
		 SELECT CASE WHEN i%4=0 THEN 'other-project' ELSE 'selected-project' END,
		        CASE WHEN i%7=0 THEN NULL ELSE ((i*97)%211)+1 END FROM n`,
	} {
		args := []any{}
		if strings.Contains(statement, "i<?") {
			args = append(args, rows)
		}
		if _, err := db.Exec(statement, args...); err != nil {
			b.Fatal(err)
		}
	}
	return db
}

type fixtureMembership struct{ id, end int64 }

func readFixtureMemberships(b testing.TB, db *sql.DB, query string, args ...any) []fixtureMembership {
	b.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close()
	var out []fixtureMembership
	for rows.Next() {
		var item fixtureMembership
		if err := rows.Scan(&item.id, &item.end); err != nil {
			b.Fatal(err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		b.Fatal(err)
	}
	return out
}

func TestMembershipSelectorOrderedSeekKeepsExactReadOnlyEligibility(t *testing.T) {
	db := selectorFixture(t, 2500)
	const project, floor, limit = "selected-project", 150, 17
	ordered := membershipSelectorFixture + " ORDER BY end_revision,rowid LIMIT ?"
	rows, err := db.Query("EXPLAIN QUERY PLAN "+ordered, project, floor, limit)
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	serialized := strings.ToUpper(strings.Join(plan, " "))
	if !strings.Contains(serialized, "FIXTURE_MEMBERS_SNAPSHOT_END") || strings.Contains(serialized, "TEMP B-TREE") {
		t.Fatalf("ordered seek should stop in the project index: %v", plan)
	}

	all := readFixtureMemberships(t, db, membershipSelectorFixture+" ORDER BY rowid", project, floor)
	slices.SortFunc(all, func(a, b fixtureMembership) int {
		if a.end != b.end {
			return int(a.end - b.end)
		}
		return int(a.id - b.id)
	})
	if len(all) <= limit || all[len(all)-1].end != floor {
		t.Fatal("fixture must exercise more than one page and the inclusive floor")
	}
	var got []fixtureMembership
	for page := readFixtureMemberships(t, db, ordered, project, floor, limit); len(page) != 0; {
		got = append(got, page...)
		if len(got) > len(all) {
			t.Fatal("cursor repeated an already read page")
		}
		last := page[len(page)-1]
		page = readFixtureMemberships(t, db, membershipSelectorFixture+
			" AND (end_revision,rowid)>(?,?) ORDER BY end_revision,rowid LIMIT ?", project, floor, last.end, last.id, limit)
	}
	if !slices.Equal(got, all) {
		t.Fatalf("ordered pages changed eligibility or lost ties: got %d rows, want %d", len(got), len(all))
	}
}

func TestMembershipDeleteBatchUsesSnapshotIndexWithoutSorting(t *testing.T) {
	db := selectorFixture(t, 3500)
	const table, project, floor = "review_pull_memberships", "selected-project", 150
	const where = "project_id=? AND end_revision IS NOT NULL AND end_revision<=?"
	if _, err := db.Exec("ALTER TABLE fixture_members RENAME TO " + ident(table)); err != nil {
		t.Fatal(err)
	}
	statement := selectHistoryRowsSQL(table, where)
	plan, err := db.Query("EXPLAIN QUERY PLAN "+statement, project, floor)
	if err != nil {
		t.Fatal(err)
	}
	var details []string
	for plan.Next() {
		var id, parent, unused int
		var detail string
		if err := plan.Scan(&id, &parent, &unused, &detail); err != nil {
			plan.Close()
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := plan.Err(); err != nil {
		t.Fatal(err)
	}
	if err := plan.Close(); err != nil {
		t.Fatal(err)
	}
	text := strings.ToUpper(strings.Join(details, " "))
	if !strings.Contains(text, "FIXTURE_MEMBERS_SNAPSHOT_END") || strings.Contains(text, "TEMP B-TREE FOR ORDER BY") {
		t.Fatalf("actual selection must seek the existing end index without a sort: %v", details)
	}

	eligible := "SELECT rowid,end_revision FROM " + ident(table) + " WHERE " + where + " ORDER BY end_revision,rowid"
	initial := readFixtureMemberships(t, db, eligible, project, floor)
	if len(initial) <= BatchRows || initial[len(initial)-1].end != floor {
		t.Fatal("fixture did not include multiple batches and an exact-floor row")
	}
	survivors := "SELECT rowid,COALESCE(end_revision,0) FROM " + ident(table) +
		" WHERE project_id<>? OR end_revision IS NULL OR end_revision>? ORDER BY rowid"
	before := readFixtureMemberships(t, db, survivors, project, floor)
	kept := before[0].id
	for len(initial) > 0 {
		want := min(len(initial), BatchRows)
		var ids []int64
		for _, row := range initial[:want] {
			ids = append(ids, row.id)
		}
		// A row that is no longer eligible must survive being listed.
		keys, err := json.Marshal(append(ids, kept))
		if err != nil {
			t.Fatal(err)
		}
		res, err := db.Exec(deleteHistoryRowsSQL(table, where), string(keys), project, floor)
		if err != nil {
			t.Fatal(err)
		}
		if count, err := res.RowsAffected(); err != nil || count != int64(want) {
			t.Fatalf("delete did not stop at its row budget: count=%d want=%d err=%v", count, want, err)
		}
		initial = initial[want:]
		if got := readFixtureMemberships(t, db, eligible, project, floor); !slices.Equal(got, initial) {
			t.Fatal("batch skipped or revisited an eligible revision")
		}
	}
	if got := readFixtureMemberships(t, db, survivors, project, floor); !slices.Equal(got, before) {
		t.Fatal("delete changed open, above-floor, or other-project memberships")
	}
}

func BenchmarkMembershipSelectorReadOnly(b *testing.B) {
	for _, n := range []int{10000, 100000} {
		for _, order := range []struct{ name, sql string }{
			{"rowid", " ORDER BY rowid LIMIT ?"},
			{"end_revision_rowid", " ORDER BY end_revision,rowid LIMIT ?"},
		} {
			b.Run(fmt.Sprintf("%d/%s", n, order.name), func(b *testing.B) {
				db := selectorFixture(b, n)
				b.StopTimer()
				stmt, err := db.Prepare(membershipSelectorFixture + order.sql)
				if err != nil {
					b.Fatal(err)
				}
				defer stmt.Close()
				b.StartTimer()
				for b.Loop() {
					rows, err := stmt.Query("selected-project", 150, BatchRows)
					if err != nil {
						b.Fatal(err)
					}
					count := 0
					for rows.Next() {
						var id, end int64
						if err := rows.Scan(&id, &end); err != nil {
							b.Fatal(err)
						}
						count++
					}
					if err := rows.Err(); err != nil {
						b.Fatal(err)
					}
					if err := rows.Close(); err != nil {
						b.Fatal(err)
					}
					if count != BatchRows {
						b.Fatalf("got %d rows, want %d", count, BatchRows)
					}
				}
			})
		}
	}
}
