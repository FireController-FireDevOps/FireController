package search

import (
	"strings"
	"testing"
)

func TestSearchFollowsEndedReviewMembershipBeforeRanking(t *testing.T) {
	f := newFixture(t)
	// The removed run deliberately ranks above the retained run for the same query.
	old := review(0, "removed", strings.Repeat("platypus ", 30))
	kept := review(0, "kept", "A surviving platypus amid "+strings.Repeat("long text ", 70))
	old.Queue[0].Runs = append(old.Queue[0].Runs, kept.Queue[0].Runs[0])
	f.write("POST", "project_one/reviews/observations", old)
	f.must(f.index.follow(t.Context()))
	before := f.search("one", "platypus", "&kind=finding&limit=1")
	if before.Counts.Finding != 2 || len(before.Items) != 1 ||
		!strings.Contains(before.Items[0].Snippet, "platypus platypus") || !before.HasMore {
		t.Fatalf("expected removed run to occupy the first rank: %+v", before)
	}

	// A full observation omits only the removed run. Its historical membership now
	// has an end_revision but no new start_revision. The retained run is still live.
	next := review(1, "kept", kept.Queue[0].Runs[0].Findings[0].Detail)
	f.write("POST", "project_one/reviews/observations", next)
	var ended, live int
	f.must(f.store.DB().QueryRow("SELECT count(*) FROM review_run_memberships m JOIN review_run_versions v ON m.project_id=v.project_id AND m.id=v.id AND m.version_revision=v.version_revision WHERE m.project_id='project_one' AND v.source_run_id='removed' AND m.end_revision=2").Scan(&ended))
	f.must(f.store.DB().QueryRow("SELECT count(*) FROM review_current_runs WHERE project_id='project_one'").Scan(&live))
	if ended != 1 || live != 1 {
		t.Fatalf("expected actual ended membership and retained run: ended=%d current=%d", ended, live)
	}

	// Event following, not the six-hour full comparison, must evict the stale
	// ranked owner and expose the surviving match even with a one-result page.
	f.must(f.index.follow(t.Context()))
	after := f.search("one", "platypus", "&kind=finding&limit=1")
	if after.Counts.Finding != 1 || len(after.Items) != 1 ||
		!strings.Contains(after.Items[0].Snippet, "surviving platypus") || after.HasMore || after.Cursor != "" {
		t.Fatalf("ended review membership consumed current result page: %+v", after)
	}
}

// The primary history already has both project/revision indexes. Follow must
// not scan all of a project's retained review memberships for every event.
func TestObservedRunRefsUseBothSnapshotIndexes(t *testing.T) {
	f := newFixture(t)
	rows, err := f.store.DB().Query("EXPLAIN QUERY PLAN "+observedRunRefsSQL,
		"project_one", 2, "project_one", 2)
	f.must(err)
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		f.must(rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	f.must(rows.Err())
	combined := strings.Join(plan, "\n")
	for _, index := range []string{"review_run_memberships_snapshot_start", "review_run_memberships_snapshot_end"} {
		if !strings.Contains(combined, index) {
			t.Fatalf("snapshot lookup does not use %s: %s", index, combined)
		}
	}
}

// An older executable could already advance past the removal event. Reopening
// its side file must rebuild instead of waiting for another review observation.
func TestSearchRebuildsOldCursorAfterEndedMembership(t *testing.T) {
	for _, version := range []string{"3", "4", "5"} {
		t.Run(version, func(t *testing.T) {
			f := newFixture(t)
			old := review(0, "removed", "Platypus")
			f.write("POST", "project_one/reviews/observations", old)
			f.must(f.index.follow(t.Context()))
			next := review(1, "kept", "Current wombat")
			f.write("POST", "project_one/reviews/observations", next)
			var cursor int64
			f.must(f.store.DB().QueryRow("SELECT max(sequence) FROM events").Scan(&cursor))
			_, err := f.index.writer.Exec("UPDATE state SET value=? WHERE key='cursor'", cursor)
			f.must(err)
			_, err = f.index.writer.Exec("UPDATE state SET value=? WHERE key='identity'", version+":"+f.store.InstanceID())
			f.must(err)
			f.index.close()
			f.must(f.index.open(t.Context()))
			if got := f.search("one", "platypus", ""); !got.Indexing || got.Counts.Finding != 0 {
				t.Fatalf("stale version %s index was opened: %+v", version, got)
			}
			f.must(f.index.compare(t.Context()))
			if got := f.search("one", "wombat", ""); got.Indexing || got.Counts.Finding != 1 || len(got.Items) != 1 {
				t.Fatalf("current membership was not rebuilt: %+v", got)
			}
		})
	}
}
