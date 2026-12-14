package reviewexec

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

type countedLateHostedQuery struct {
	EvidenceQuery
	queries int
}

func (q *countedLateHostedQuery) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.queries++
	return q.EvidenceQuery.QueryContext(ctx, query, args...)
}

func TestLateHostedReplacementUsesFirstRecordedIssuance(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE review_operations (id TEXT, attempt_id TEXT, project_id TEXT, pull_number INTEGER DEFAULT 2, channel TEXT DEFAULT 'hosted', state TEXT, reason TEXT, updated_at TEXT)`)
	exec(`CREATE TABLE review_round_operation_bindings (operation_id TEXT, project_id TEXT, pull_number INTEGER, channel TEXT, epoch INTEGER, grant_revision INTEGER)`)
	exec(`CREATE TABLE review_execution_attempts (id TEXT, operation_id TEXT, project_id TEXT, external_id TEXT)`)
	exec(`CREATE TABLE review_execution_transitions (attempt_id TEXT, revision INTEGER, external_id TEXT, created_at TEXT, PRIMARY KEY(attempt_id,revision))`)
	exec(`INSERT INTO review_round_operation_bindings VALUES ('prior','project',2,'hosted',1,2)`)
	add := func(id, issued string, grant int) {
		exec(`INSERT INTO review_round_operation_bindings VALUES (?,'project',2,'hosted',1,?)`, id, grant)
		exec(`INSERT INTO review_operations(id,attempt_id,project_id) VALUES (?,?,'project')`, id, id+"-attempt")
		exec(`INSERT INTO review_execution_attempts VALUES (?,?,'project',?)`, id+"-attempt", id, id+"-trigger")
		exec(`INSERT INTO review_execution_transitions VALUES (?,1,'','2026-11-17T11:59:58Z')`, id+"-attempt")
		if issued != "" {
			exec(`INSERT INTO review_execution_transitions VALUES (?,2,?,?)`, id+"-attempt", id+"-trigger", issued)
			exec(`INSERT INTO review_execution_transitions VALUES (?,3,?,'2026-11-17T12:00:01Z')`, id+"-attempt", id+"-trigger")
		}
	}
	add("issued-after", "2026-11-17T12:00:00.100000001Z", 2)
	add("different-grant", "2026-11-17T11:59:59.1Z", 3)
	add("no-issuance-witness", "", 2)
	prior := Operation{ID: "prior", ProjectID: "project", PullNumber: 2, UpdatedAt: "2026-11-17T11:59:59Z"}
	const through = "2026-11-17T12:00:00.1Z"
	assertReplacement := func(want string) {
		t.Helper()
		if got, err := lateHostedReplacement(t.Context(), db, prior, 1, through); err != nil || got != want {
			t.Fatalf("replacement = %q, %v; want %q", got, err, want)
		}
	}
	assertReplacement("")
	add("later", "2026-11-17T12:00:00.000000001Z", 2)
	add("earliest", "2026-11-17T12:00:00Z", 2)
	assertReplacement("earliest")
	add("aaa-tied", "2026-11-17T12:00:00Z", 2)
	assertReplacement("aaa-tied")

	q := &countedLateHostedQuery{EvidenceQuery: db}
	assertMemo := func(memo lateHostedReplacementMemo, p Operation, want string, queries int) {
		t.Helper()
		got, err := memo.resolve(t.Context(), q, p, 1, through)
		if err != nil || got != want || q.queries != queries {
			t.Fatalf("replacement = %q, %v after %d queries; want %q after %d", got, err, q.queries, want, queries)
		}
	}
	memo := make(lateHostedReplacementMemo)
	assertMemo(memo, prior, "aaa-tied", 1)
	assertMemo(memo, prior, "aaa-tied", 1)

	// Absence is also a resolution; a different prior must stay independent.
	other := prior
	other.ID = "other"
	assertMemo(memo, other, "", 2)
	assertMemo(memo, other, "", 2)
	assertMemo(make(lateHostedReplacementMemo), prior, "aaa-tied", 3)
	assertMemo(nil, prior, "aaa-tied", 4)
	// An uncached lookup must complete even though validation gets only one
	// connection, and must not extend the exemption to a different operation.
	exec(`CREATE TABLE review_round_external_credits (batch_id TEXT, project_id TEXT, pull_number INTEGER, channel TEXT, epoch INTEGER, completed_at TEXT)`)
	exec(`INSERT INTO review_round_external_credits VALUES ('prior','project',2,'hosted',1,?)`, through)
	exec(`INSERT INTO review_operations(id,project_id,state,reason,updated_at) VALUES ('prior','project','cancelled','operator_abandoned_pending',?)`, prior.UpdatedAt)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	memo = make(lateHostedReplacementMemo)
	for _, tc := range []struct {
		operation string
		want      bool
	}{{"aaa-tied", true}, {"later", false}} {
		if got, err := lateHostedCreditCoversReplacement(ctx, db, "project", 2, 1, tc.operation, memo); err != nil || got != tc.want {
			t.Fatalf("credit covers %s = %t, %v; want %t", tc.operation, got, err, tc.want)
		}
	}

}
