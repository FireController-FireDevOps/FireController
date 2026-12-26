package reviewexec

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

// A lane held on parent_moved blocks the PR only while that lane still owes
// it a review; a closed lane (or a stale decision) blocks nothing.
func TestBlockedPullsOnlyWhileLaneOwesReview(t *testing.T) {
	f := roundFixture(t)
	admin := f.scope(t, attemptProject, f.admin, true)
	head := strings.Repeat("a", 40)
	now := time.Now().UTC()
	body := `{"sequence":0,"phase":"selection","outcome":"held","candidates":[{"pull_number":2,"head_sha":"` + head + `","outcome":"held","reason":"parent_moved"},{"pull_number":3,"head_sha":"` + head + `","outcome":"held","reason":"pull_draft"}],"first_seen_at":"","last_seen_at":"","occurrences":0}`
	if _, err := f.store.DB().Exec(`INSERT INTO review_selection_decision_history(project_id,channel,phase,fingerprint,body,first_seen_at,last_seen_at,occurrences) VALUES(?,'cli','selection','f',?,?,?,1)`, attemptProject, body, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	blocked := func(since time.Time) []BlockedPull {
		t.Helper()
		var out []BlockedPull
		tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if out, err = BlockedPulls(t.Context(), tx, since); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := blocked(now.Add(-time.Minute))
	if len(got) != 1 || got[0].PullNumber != 2 || got[0].Head != head || got[0].Reason != "parent_moved" || len(got[0].Lanes) != 1 || got[0].Lanes[0] != "cli" {
		t.Fatalf("held owed PR not reported: %+v", got)
	}
	if got := blocked(now.Add(time.Minute)); len(got) != 0 {
		t.Fatalf("stale lane decision still blocks: %+v", got)
	}
	// A CLI lane decides nothing new while its review runs, however long.
	for state, want := range map[string]int{"active": 1, "failed": 0} {
		admissionSQL(t, f, `INSERT INTO review_operations (id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision) VALUES ('op-long',?,'','',1,3,'cli',?,?,1,'','','','','',1) ON CONFLICT(id) DO UPDATE SET state=excluded.state`, attemptProject, head, state)
		if got := blocked(now.Add(time.Minute)); len(got) != want {
			t.Fatalf("lane decision with a %s review: %+v", state, got)
		}
	}
	roundGrant(t, f, 2, "cli", 0, 0, 2, "open")
	roundClose(t, f, admin, 1, "close")
	if got := blocked(now.Add(-time.Minute)); len(got) != 0 {
		t.Fatalf("closed lane still blocks: %+v", got)
	}
}

func TestBlockedPullsReportsInterruptedSelectionScan(t *testing.T) {
	f := roundFixture(t)
	// Fail as SQLite steps the cursor, after QueryContext succeeded.
	f.store.DB().SetMaxOpenConns(1)
	admissionSQL(t, f, `CREATE TEMP TABLE review_selection_decision_history AS
		SELECT ?1 project_id,'cli' channel,1 sequence,'selection' phase,'9999' last_seen_at,0 value
		UNION ALL SELECT ?1,'hosted',2,'selection','9999',-9223372036854775808`, attemptProject)
	admissionSQL(t, f, `CREATE INDEX temp.selection_order ON review_selection_decision_history(project_id,channel)`)
	admissionSQL(t, f, `ALTER TABLE temp.review_selection_decision_history ADD COLUMN body TEXT AS (abs(value)) VIRTUAL`)
	tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = BlockedPulls(t.Context(), tx, time.Now()); err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("failed selection scan returned %v", err)
	}
}
