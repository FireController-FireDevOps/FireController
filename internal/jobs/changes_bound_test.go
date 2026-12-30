package jobs

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestChangeHeapRetainsOnlyNewestWithExactStableOrder(t *testing.T) {
	var got changeHeap
	all := make([]datedChange, 0, 20000)
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	// Deliberately interleave new, old, equal-time and offset representations.
	for i := 0; i < 20000; i++ {
		at := base.Add(time.Duration((i*997)%1003) * time.Nanosecond)
		if i%2 == 0 {
			at = at.In(time.FixedZone("fixture", 13*60*60))
		}
		row := datedChange{Change: Change{JobID: fmt.Sprintf("job_%03d", i/2000), Title: "same", Body: "body", At: at.Format(time.RFC3339Nano), AtIsLatestPossibleStart: i%3 == 0}, at: at, firstRevision: int64(i%2000 + 1)}
		all = append(all, row)
	}
	// SQL may supply the candidates in any order, including reverse key order.
	for _, row := range slices.Backward(all) {
		got.retain(row, maxChanges+1)
		if len(got) > maxChanges+1 || cap(got) > 2*(maxChanges+1) {
			t.Fatalf("unbounded retained rows: length %d cap %d", len(got), cap(got))
		}
	}
	// Independent oracle: legacy time-only stable sort on original row order.
	slices.SortStableFunc(all, func(a, b datedChange) int { return b.at.Compare(a.at) })
	slices.SortFunc(got, changeOrder)
	if len(got) != maxChanges+1 || !slices.Equal(got, all[:maxChanges+1]) {
		t.Fatal("bounded result differs from legacy exact stable prefix")
	}
}

func TestBoundedChangesReadMatchesLegacyPrefixAndValidatesDiscardedRows(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE job_summaries(project_id TEXT,job_id TEXT,PRIMARY KEY(project_id,job_id))")
	exec("CREATE TABLE job_change_entries(project_id TEXT,job_id TEXT,title TEXT,body TEXT,first_revision INTEGER,last_revision INTEGER,original_at TEXT,at_is_latest_possible_start INTEGER,size TEXT,PRIMARY KEY(project_id,job_id,title))")
	exec("INSERT INTO job_summaries VALUES('project_one','job_one')")
	since := time.Date(2026, 12, 8, 12, 0, 0, 500, time.UTC)
	for i := 0; i < 450; i++ {
		at := since.Add(time.Duration(i/3) * time.Nanosecond)
		if i%2 == 0 {
			at = at.In(time.FixedZone("fixture", 13*60*60))
		}
		exec("INSERT INTO job_change_entries VALUES(?,?,?,?,?,?,?,?,'big')", "project_one", "job_one", fmt.Sprintf("Title %03d", i), "body", i+1, i+1, at.Format(time.RFC3339Nano), i%2)
	}
	// SQL's coarse epoch prefilter includes this row; Go must reject its
	// timestamp relative to the exact nanosecond lower bound.
	exec("INSERT INTO job_change_entries VALUES(?,?,?,?,?,?,?,?,'big')", "project_one", "job_one", "Before cutoff", "body", 451, 451, since.Add(-time.Nanosecond).Format(time.RFC3339Nano), 0)
	all, err := ReadChanges(t.Context(), tx, "project_one", since)
	if err != nil || len(all) != 450 {
		t.Fatalf("unbounded count=%d err=%v", len(all), err)
	}
	if all[len(all)-1].Title != "Title 002" || all[0].Title != "Title 447" {
		t.Fatal("exact timestamp or stable tie ordering changed")
	}
	bounded, err := readChanges(t.Context(), tx, "project_one", since, maxChanges+1)
	if err != nil || len(bounded) != maxChanges+1 || !slices.Equal(bounded, all[:maxChanges+1]) {
		t.Fatalf("bounded prefix length=%d err=%v", len(bounded), err)
	}
	// The reader cannot turn an invalid older candidate into a successful list
	// merely because it already has more than 300 newer candidates.
	exec("INSERT INTO job_change_entries VALUES(?,?,?,?,?,?,?,?,'big')", "project_one", "job_one", "Invalid old", "body", 452, 452, "not a time", 0)
	if _, err = readChanges(t.Context(), tx, "project_one", since, maxChanges+1); err == nil {
		t.Fatal("bounded read ignored malformed candidate")
	}
}
