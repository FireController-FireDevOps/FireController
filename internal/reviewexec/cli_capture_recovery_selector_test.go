package reviewexec

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestCLICaptureRecoveryPageTracksCandidateAndCancellation(t *testing.T) {
	f := supervisorFixture(t)
	receipt := f.enqueue(t, attemptProject, "recoverable-cli", "cli", 2, 1)
	a := f.start(t, attemptProject, receipt)
	a, err := f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, attemptAnchor(attemptProject, 2), "")
	if err != nil {
		t.Fatal(err)
	}
	a, err = f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "uncertain", "capture_retention_failed", "")
	if err != nil {
		t.Fatal(err)
	}
	page, last, err := f.e.PendingCLICaptureRecoveryPage(t.Context(), "test-capability", "")
	if err != nil || len(page) != 1 || page[0].ID != a.ID || last != a.ID {
		t.Fatalf("expected original retained capture candidate and cursor, got %d %q %v", len(page), last, err)
	}
	page, last, err = f.e.PendingCLICaptureRecoveryPage(t.Context(), "test-capability", last)
	if err != nil || len(page) != 0 || last != "" {
		t.Fatalf("expected exhausted page to allow cursor wrap, got %d %q %v", len(page), last, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var failure *core.Error
	if _, _, err := f.e.PendingCLICaptureRecoveryPage(ctx, "test-capability", ""); !errors.As(err, &failure) || failure.Code != "overloaded" {
		t.Fatalf("canceled storage read was masked: %v", err)
	}
}

// Capture recovery pages are bounded by SQL candidates, not usable anchors.
func TestCLICaptureRecoveryCursorAdvancesPastAllSkippedPage(t *testing.T) {
	f := newAttemptFixture(t)
	const capabilityID = "test-capability"
	capability := f.e.capabilities[capabilityID]
	numbers := make([]int64, 17)
	for i := range numbers {
		numbers[i] = int64(i + 2)
	}
	seedLegacyExecutionConfiguration(t, f, attemptProject, "recover-empty-page-config", enrollmentConfiguration(0, numbers, []string{"cli"}))
	ids := make([]string, len(numbers))
	for i, number := range numbers {
		op := seedOperationListRow(t, f, i+1, attemptProject, "uncertain", "cli", number)
		id := fmt.Sprintf("review_attempt_%032x", i+1)
		ids[i] = id
		anchor := attemptAnchor(attemptProject, number)
		anchor.ObservedAt = "2026-12-12T13:00:00Z"
		if i < 16 {
			anchor.PullNumber = 1000 // Well-formed anchor for the wrong PR is not eligible.
		}
		admissionSQL(t, f, `INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id)
VALUES(?,?,?,?,?,'uncertain',3,?,'','')`, id, op, attemptProject, capability.Provider, capability.Account, encoded(anchor))
		admissionSQL(t, f, `UPDATE review_operations SET attempt_id=?,capability_fingerprint=? WHERE id=?`, id, capability.Fingerprint, op)
		admissionSQL(t, f, `INSERT INTO review_execution_reservations(provider,repository_id,pull_number,action_class,account,attempt_id)
VALUES(?,?,?,'cli',?,?)`, capability.Provider, anchor.RepositoryID, number, capability.Account, id)
	}
	page, cursor, err := f.e.PendingCLICaptureRecoveryPage(t.Context(), capabilityID, "")
	if err != nil || len(page) != 0 || cursor != ids[15] {
		t.Fatalf("empty first page must advance to last examined attempt: got %d %q %v", len(page), cursor, err)
	}
	page, cursor, err = f.e.PendingCLICaptureRecoveryPage(t.Context(), capabilityID, cursor)
	if err != nil || len(page) != 1 || page[0].ID != ids[16] || cursor != ids[16] {
		t.Fatalf("next page must return the valid retained attempt: got %d %q %v", len(page), cursor, err)
	}
	page, cursor, err = f.e.PendingCLICaptureRecoveryPage(t.Context(), capabilityID, cursor)
	if err != nil || len(page) != 0 || cursor != "" {
		t.Fatalf("exhausted page must permit wrap: got %d %q %v", len(page), cursor, err)
	}
}
