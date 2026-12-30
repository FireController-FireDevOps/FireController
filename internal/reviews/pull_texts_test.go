package reviews

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// pullSummaries reads every retained version's summaries, wherever they are.
func pullSummaries(t *testing.T, f *apiFixture, shared bool) map[string][2]string {
	t.Helper()
	columns := "v.recent_runs_json,v.latest_attempts_json"
	if shared {
		columns = "COALESCE((SELECT t.body FROM review_pull_texts t WHERE t.id=v.recent_runs_text),v.recent_runs_json),COALESCE((SELECT t.body FROM review_pull_texts t WHERE t.id=v.latest_attempts_text),v.latest_attempts_json)"
	}
	rows, err := f.store.DB().QueryContext(t.Context(), "SELECT project_id,number,version_revision,"+columns+" FROM review_pull_versions v")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][2]string{}
	for rows.Next() {
		var k pullVersionKey
		var texts [2]string
		if err := rows.Scan(&k.project, &k.number, &k.revision, &texts[0], &texts[1]); err != nil {
			t.Fatal(err)
		}
		out[k.cursor()] = texts
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		t.Fatal("no versions", err)
	}
	return out
}

func undoPullTexts(t *testing.T, f *apiFixture) {
	t.Helper()
	// Recreate v14 from today's schema in reverse migration order.
	for _, name := range []string{"undo_finding_severity.sql", "undo_pull_texts.sql"} {
		script, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.DB().ExecContext(t.Context(), string(script)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestPullTextsUpgradeBackfillAndUndoKeepEveryByte(t *testing.T) {
	f := newAPIFixture(t)
	var pulls []PullInput
	for number := int64(1); number <= 3; number++ {
		pull := nativePull(number)
		pull.Runs = append(pull.Runs, nativeRun(fmt.Sprintf("texts-run-%d", number)))
		pulls = append(pulls, pull)
	}
	f.observe(t, reviewRequest(0, pulls), "texts-import")
	publish := func(name string) {
		t.Helper()
		for number := int64(1); number <= 3; number++ {
			attempt := nativeAttempt(fmt.Sprintf("%s-%d", name, number), "prepared")
			mustNativePublish(t, f, NativePublication{Pull: nativePull(number), Attempt: &attempt})
		}
	}
	publish("texts-before")
	want := pullSummaries(t, f, true)
	var versions, texts, references int
	if err := f.store.DB().QueryRow(`SELECT (SELECT count(*) FROM review_pull_versions),(SELECT count(*) FROM review_pull_texts),(SELECT count(recent_runs_text)+count(latest_attempts_text) FROM review_pull_versions)`).Scan(&versions, &texts, &references); err != nil {
		t.Fatal(err)
	}
	if references <= texts || texts == 0 {
		t.Fatal("unchanged summaries were not shared", versions, texts, references)
	}

	// The database the previous release left behind. That release refuses to
	// back up a clean-up record naming a table it doesn't know.
	if _, err := f.store.DB().Exec(`INSERT INTO metadata(key,value) VALUES('retention:last_pass','{"deleted":{"review_pull_texts":1}}')`); err != nil {
		t.Fatal(err)
	}
	undoPullTexts(t, f)
	var named int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM metadata WHERE key||value LIKE '%review_pull_texts%'`).Scan(&named); err != nil || named != 0 {
		t.Fatal("undo left a record naming the dropped table", named, err)
	}
	if got := pullSummaries(t, f, false); !maps.Equal(got, want) {
		t.Fatal("undo changed a summary")
	}
	if err := EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if same, err := core.MatchesBaselineSchema(t.Context(), f.store.DB()); err != nil || !same {
		t.Fatal("upgraded schema differs from a new database", err)
	}
	if pending, _, err := core.BackfillPending(t.Context(), f.store.DB(), core.ReviewPullTextsBackfill); err != nil || !pending {
		t.Fatal("upgrade recorded no pending backfill", err)
	}
	check := func(stage string) {
		t.Helper()
		got := pullSummaries(t, f, true)
		for key, text := range want {
			if got[key] != text {
				t.Fatal("summary changed", stage, key)
			}
		}
		if err := ValidatePullTexts(t.Context(), f.store.DB()); err != nil {
			t.Fatal(stage, err)
		}
		if err := ValidateCurrentSummaries(t.Context(), f.store.DB()); err != nil {
			t.Fatal(stage, err)
		}
		if err := ValidateAttemptReasonsHistory(t.Context(), f.store.DB()); err != nil {
			t.Fatal(stage, err)
		}
	}
	check("before the backfill")

	// One version per batch, with a live write between batches.
	cursor, done := "", false
	for batch := 0; !done; batch++ {
		err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			cursor, _, done, err = sharePullTexts(ctx, tx, cursor, 1)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		check(fmt.Sprintf("batch %d", batch))
		if batch == 1 {
			publish("texts-during")
			want = pullSummaries(t, f, true)
		}
	}
	if err := f.store.CompleteBackfills(t.Context(), []core.Backfill{PullTextsBackfill()}, nil); err != nil {
		t.Fatal(err)
	}
	check("after the backfill")
	var inline int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM review_pull_versions WHERE length(recent_runs_json)>=64 OR length(latest_attempts_json)>=64`).Scan(&inline); err != nil || inline != 0 {
		t.Fatal("summaries left in their versions", inline, err)
	}
	undoPullTexts(t, f)
	if got := pullSummaries(t, f, false); !maps.Equal(got, want) {
		t.Fatal("undo after the backfill changed a summary")
	}
}

func TestPullVersionCursorFollowsPrimaryKeyOrder(t *testing.T) {
	keys := []pullVersionKey{{"p", 1, 9}, {"p", 1, 10}, {"p", 2, 1}, {"p", 10, 1}, {"p-1", 1, 1}, {"p1", 1, 1}, {"p_1", 1, 1}, {"pa", 1, 1}}
	var cursors []string
	for _, key := range keys {
		cursors = append(cursors, key.cursor())
		if parsed, err := parsePullVersionCursor(key.cursor()); err != nil || parsed != key {
			t.Fatal(key, parsed, err)
		}
	}
	if !slices.IsSorted(cursors) {
		t.Fatal("cursor order differs from the primary key", cursors)
	}
}

func TestPullTextsUndoRefusesSeveritySchema(t *testing.T) {
	f := newAPIFixture(t)
	undo, err := os.ReadFile("testdata/undo_pull_texts.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := f.store.DB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(t.Context(), string(undo)); err == nil {
		t.Fatal("schema 15 undo skipped the severity rollback")
	}
	// sqlite3 -bail closes the connection on error, rolling back its transaction.
	if _, err = conn.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	var version string
	if err = conn.QueryRowContext(t.Context(), "SELECT value FROM metadata WHERE key='schema:reviews'").Scan(&version); err != nil || version != "16" {
		t.Fatalf("reviews version after refusal %q: %v", version, err)
	}
}
