package reviewexec

import (
	"context"
	"strings"
	"testing"
)

func TestRecoverUnreadHostedReportsFailedScan(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	a := f.start(t, attemptProject, f.enqueue(t, attemptProject, "failed-scan", "hosted", 2, 1))
	admissionSQL(t, f, `UPDATE review_execution_attempts SET state='failed' WHERE id=?`, a.ID)
	admissionSQL(t, f, `UPDATE review_operations SET state='failed',reason=? WHERE id=?`, HostedFinishedIncompleteReason, a.OperationID)
	// Make the release lookup fail while SQLite is stepping the cursor.
	f.store.DB().SetMaxOpenConns(1)
	admissionSQL(t, f, `CREATE TEMP VIEW review_hosted_unread_releases AS SELECT abs(-9223372036854775808) attempt_id`)
	f.e.hostedRetainedDecoder = func(context.Context, *Engine, string, string, string, string) (ReviewEvidenceInput, error) {
		t.Fatal("decoded from a failed scan")
		return ReviewEvidenceInput{}, nil
	}
	var diagnostics strings.Builder
	if got := f.e.RecoverUnreadHosted(t.Context(), &diagnostics); got != 0 || !strings.Contains(diagnostics.String(), "overflow") {
		t.Fatalf("recovered %d, diagnostics %q", got, diagnostics.String())
	}
}
