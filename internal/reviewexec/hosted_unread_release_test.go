package reviewexec

import (
	"context"
	"strings"
	"testing"
)

func TestRecoverUnreadHostedReportsFailedScan(t *testing.T) {
	f := newAttemptFixture(t)
	// The first row is readable. SQLite reports the overflow only when
	// the recovery cursor steps to the second operation.
	f.store.DB().SetMaxOpenConns(1)
	admissionSQL(t, f, `CREATE TEMP TABLE review_operations AS
     SELECT 'a' id,1 created_at,'a' attempt_id,'failed' state,'hosted' channel,? reason,1 pull_number
     UNION ALL SELECT 'b',2,'b','failed','hosted',?,-9223372036854775808`, HostedFinishedIncompleteReason, HostedFinishedIncompleteReason)
	admissionSQL(t, f, `CREATE INDEX temp.review_operations_pending ON review_operations(state,created_at,id)`)
	admissionSQL(t, f, `ALTER TABLE temp.review_operations ADD COLUMN project_id TEXT AS (abs(pull_number)) VIRTUAL`)
	f.e.hostedRetainedDecoder = func(context.Context, *Engine, string, string, string, string) (ReviewEvidenceInput, error) {
		t.Fatal("decoded from a failed scan")
		return ReviewEvidenceInput{}, nil
	}
	var diagnostics strings.Builder
	if got := f.e.RecoverUnreadHosted(t.Context(), &diagnostics); got != 0 || !strings.Contains(diagnostics.String(), "overflow") {
		t.Fatalf("recovered %d, diagnostics %q", got, diagnostics.String())
	}
}
