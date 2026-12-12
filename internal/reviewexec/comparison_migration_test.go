package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// This models the genuine predecessor of the new ADDITIVE comparison domain.
// All pre-existing journal/evidence/adjudication schemas retain their exact DDL
// and data. No older physical schema is manufactured by relabeling its version.
// Follow the existing projectionDigest pattern, retaining exact complete row
// encodings rather than merely aggregate counts. These are bounded synthetic
// fixtures; failure output never dumps capture, receipt or finding bodies.
func comparisonSourceRows(t *testing.T, f *attemptFixture) map[string][]string {
	t.Helper()
	queries := map[string]string{
		"source-schema": `SELECT type,name,tbl_name,sql FROM sqlite_master WHERE name NOT LIKE 'review_comparison_%' AND tbl_name NOT LIKE 'review_comparison_%' ORDER BY type,name`,
		"metadata":      `SELECT * FROM metadata WHERE key!='schema:review_comparison'`,
	}
	for _, table := range []string{"projects", "credentials", "grants", "review_execution_config", "review_operations", "review_execution_attempts", "review_execution_reservations", "review_execution_transitions", "review_execution_evidence", "review_hosted_observations", "review_adjudication_state", "review_adjudication_changes", "review_finding_routes", "review_finding_route_revisions", "review_policy_config", "events", "receipts"} {
		queries[table] = "SELECT * FROM " + table
	}
	out := map[string][]string{}
	for name, query := range queries {
		rows, err := f.store.DB().Query(query)
		if err != nil {
			t.Fatal("source conservation query", name, err)
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		values := []string{}
		for rows.Next() {
			record, ptrs := make([]any, len(columns)), make([]any, len(columns))
			for i := range record {
				ptrs[i] = &record[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			body, err := json.Marshal(record)
			if err != nil {
				rows.Close()
				t.Fatal(err)
			}
			values = append(values, string(body))
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
		sort.Strings(values)
		out[name] = values
	}
	return out
}

func comparisonMigrationProofs(t *testing.T, f *attemptFixture) []comparisonProof {
	t.Helper()
	rows, err := f.store.DB().Query(`SELECT ` + comparisonProofColumns + ` FROM review_comparison_proofs ORDER BY operation_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	result := []comparisonProof{}
	for rows.Next() {
		proof, err := scanComparisonProof(rows)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, proof)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func comparisonMigrationFixture(t *testing.T) (*attemptFixture, Attempt, SourcePlan) {
	t.Helper()
	f, a, id, current := coverageFixture(t, 1, false)
	routed := routeCreate(t, f, id, "migration-route", routeRequest(0, 0, 4))
	adjudicationComplete(t, f, a)
	body, err := f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false), "migration-finalize", id, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(1)})
	adjudicationReceipt(t, body, err, id, "finalized", 2)
	routeDecision(t, f, routed.ID, "migration-receiver-reject", 1, "rejected")
	routeDecision(t, f, routed.ID, "migration-receiver-reverse", 2, "accepted")
	routeFix(t, f, routed.ID, "migration-receiver-fix", 3, "", strings.Repeat("f", 40))
	comparisonCompleteMissingCapture(t, f, "migration-old-cli-missing", "cli", strings.Repeat("9", 40))
	comparisonCompleteMissingCapture(t, f, "migration-old-hosted-missing", "hosted", strings.Repeat("8", 40))
	coverageComparison(t, f, a, current, ComparisonState{Covered: true, Pending: true})
	hostedComparisonRead(t, f, a, current, ComparisonState{Pending: true})
	return f, a, current
}

func TestComparisonProofSetRefusesMissingOrMismatchedAuthority(t *testing.T) {
	f, _, _ := comparisonMigrationFixture(t)
	before, proofs := comparisonSourceRows(t, f), comparisonMigrationProofs(t, f)
	if err := validateComparisonProofSet(t.Context(), f.store.DB()); err != nil {
		t.Fatal("valid comparison set refused", err)
	}
	for _, tc := range []struct{ name, mutation string }{
		{"missing", `DROP TRIGGER review_comparison_proofs_retain; DELETE FROM review_comparison_proofs`},
		{"orphan", `PRAGMA defer_foreign_keys=ON; UPDATE review_comparison_proofs SET operation_id='missing-operation' WHERE operation_id=(SELECT min(operation_id) FROM review_comparison_proofs)`},
		{"empty-identity", `PRAGMA defer_foreign_keys=ON; UPDATE review_comparison_proofs SET operation_id='' WHERE operation_id=(SELECT min(operation_id) FROM review_comparison_proofs)`},
		{"wrong-project", `UPDATE review_comparison_proofs SET project_id='exec-project-two'`},
		{"wrong-pull", `UPDATE review_comparison_proofs SET pull_number=pull_number+1`},
		{"wrong-channel", `UPDATE review_comparison_proofs SET channel=CASE channel WHEN 'cli' THEN 'hosted' ELSE 'cli' END`},
		{"noncompleted-operation", `UPDATE review_operations SET state='failed' WHERE state='completed'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checked := false
			err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, tc.mutation); err != nil {
					return err
				}
				checked = true
				return validateComparisonProofSet(ctx, tx)
			})
			if !checked || err == nil {
				t.Fatal("set mismatch did not reach validation/refusal", checked, err)
			}
			if !reflect.DeepEqual(before, comparisonSourceRows(t, f)) || !reflect.DeepEqual(proofs, comparisonMigrationProofs(t, f)) {
				t.Fatal("refused set check changed retained authority or proofs")
			}
		})
	}
	// Set membership is insufficient for maintenance: a forged anchor has the
	// right owner but must still fail the exported full re-derivation boundary.
	err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE review_comparison_proofs SET candidate_sha=?`, strings.Repeat("e", 40)); err != nil {
			return err
		}
		if err := validateComparisonProofSet(ctx, tx); err != nil {
			t.Error("derived-value mutation unexpectedly changed the set", err)
			return err
		}
		return ValidateComparisonProofs(ctx, tx)
	})
	if err == nil || !reflect.DeepEqual(proofs, comparisonMigrationProofs(t, f)) {
		t.Fatal("full validation lost derived-value rejection/rollback", err)
	}
}

// Build more than one migration page through real journal/capture/adjudication
// APIs. These are local synthetic captures, not live provider executions.
