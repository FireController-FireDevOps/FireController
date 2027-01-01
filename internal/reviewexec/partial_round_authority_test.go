package reviewexec

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func recordPartialRoundCapture(t *testing.T, f *attemptFixture, usable, exitProven bool) (string, string) {
	t.Helper()
	receipt := f.enqueue(t, attemptProject, "partial-round-op", "cli", 2, 1)
	roundBind(t, f, receipt.ID)
	return receipt.ID, recordPartialCapture(t, f, receipt, usable, exitProven)
}

func recordPartialCapture(t *testing.T, f *attemptFixture, receipt Receipt, usable, exitProven bool) string {
	t.Helper()
	a := f.start(t, attemptProject, receipt)
	anchor := attemptAnchor(attemptProject, 2)
	anchor.ParentSHA = anchor.BaseSHA
	var err error
	a, err = f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, anchor, "")
	if err != nil {
		t.Fatal(err)
	}
	finished := time.Now().UTC()
	if exitProven {
		if err := f.e.RecordCLIProcessExit(t.Context(), attemptProject, a.ID, finished); err != nil {
			t.Fatal(err)
		}
	}
	digest := strings.Repeat("12", 32)
	var findings []reviewprovider.ParsedFinding
	if usable {
		findings = []reviewprovider.ParsedFinding{{Title: "Retained finding", Detail: "Reviewed path", Severity: "high", Path: "checked.go"}}
	}
	evidence, err := f.e.RecordReviewEvidence(t.Context(), attemptProject, a.ID, ReviewEvidenceInput{
		CaptureID: "review_capture_" + digest[:32], CaptureSHA256: digest, CaptureBytes: 1024,
		StartedAt:      finished.Add(-time.Second).Format(time.RFC3339Nano),
		FinishedAt:     finished.Format(time.RFC3339Nano),
		ExpectedAnchor: anchor,
		Review:         reviewprovider.ParsedReview{Outcome: "failed", ReviewedFiles: []string{"checked.go"}, Findings: findings, ReportedFindings: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "failed", "capture_retained", ""); err != nil {
		t.Fatal(err)
	}
	op, err := readOperation(t.Context(), f.store.DB(), attemptProject, receipt.ID)
	wantReason := "capture_retained"
	if usable && exitProven {
		wantReason = "coverage_partial"
	}
	if err != nil || op.State != "failed" || op.Reason != wantReason {
		t.Fatalf("live settlement = %+v, %v; want failed/%s", op, err, wantReason)
	}
	return evidence.ID
}

func TestFinalizedUsablePartialKeepsFindingsWithoutSpendingRound(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "cli", 0, 0, 1, "partial-round-grant")
	operation, evidence := recordPartialRoundCapture(t, f, true, true)
	var err error
	publish := func() {
		t.Helper()
		if _, err = f.e.PublishEvidence(t.Context(), attemptProject, evidence, cliPublicationPull(2)); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	if got := roundRead(t, f, 2, "cli"); got.Used != 0 || roundPendingCount(t, f, 2, "cli") != 1 {
		t.Fatalf("usable partial must reserve but not credit the round: %+v", got)
	}
	_, err = f.e.Enqueue(t.Context(), f.scope(t, attemptProject, f.writer, false), "competing-partial-round-op", Request{
		ExpectedConfigurationRevision: 1, PullNumber: 2, Channel: "cli", HeadSHA: strings.Repeat("a", 40),
	})
	attemptCode(t, err, "review_round_capacity")
	adjudicationDecide(t, f, evidence, "settle-subset", 0, 0, "accepted")
	if got := roundRead(t, f, 2, "cli"); got.Used != 0 {
		t.Fatalf("unfinalized partial spent a round: %+v", got)
	}
	if _, err = f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false), "finalize-subset", evidence, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(1)}); err != nil {
		t.Fatal(err)
	}
	publish()
	if got := roundRead(t, f, 2, "cli"); got.Used != 0 || got.Dry != 0 || roundPendingCount(t, f, 2, "cli") != 0 {
		t.Fatalf("settled partial round = %+v", got)
	}
	detail := cliPublicationDetail(t, f, 2, evidence)
	if !detail.Run.Finalized || detail.Run.Complete || detail.Run.Attributable || detail.Run.Accepted != 1 {
		t.Fatalf("partial archive facts = %+v", detail.Run)
	}
	if got := attemptCount(t, f.store, "SELECT count(*) FROM review_comparison_proofs WHERE operation_id=?", operation); got != 0 {
		t.Fatal("partial earned full comparison proof")
	}
	if err = ValidateRoundSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal(err)
	}
}

// A CLI review that stopped early leaves no completed-round proof, so closing
// its lane must not hide the findings it saved from the merge gate.
func TestMergeGateHoldsForFindingsOfAnUnfinishedCLIReview(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	assessmentPolicy(t, f, 1, []string{"cli"}, []string{})
	receipt := f.enqueue(t, attemptProject, "partial-round-op", "cli", 2, 1)
	evidence := recordPartialCapture(t, f, receipt, true, true)
	zero := int64(0)
	if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "close-partial-lane", 2, "cli",
		RoundControlRequest{ExpectedRevision: &zero, Action: "close"}); err != nil {
		t.Fatal(err)
	}
	project, err := f.e.MergeGateProject(t.Context(), attemptProject)
	if err != nil {
		t.Fatal(err)
	}
	holds := func(want ...string) {
		t.Helper()
		got, err := f.e.MergeGateReviewReasons(t.Context(), project, 2)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("merge gate reasons %v, want %v: %v", got, want, err)
		}
	}
	holds("review_evidence_pending")
	adjudicationDecide(t, f, evidence, "accept-partial", 0, 0, "accepted")
	holds("review_evidence_pending")
	adjudicationDecide(t, f, evidence, "reject-partial", 1, 0, "rejected")
	holds()
}

func TestDiagnosticPartialWithMismatchedFindingCountDoesNotReserveRound(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "cli", 0, 0, 1, "diagnostic-round-grant")
	_, id := recordPartialRoundCapture(t, f, false, true)
	if got := roundPendingCount(t, f, 2, "cli"); got != 0 {
		t.Fatalf("diagnostic capture unexpectedly retained %d slots", got)
	}
	roundSnapshotValid(t, f)
	f.enqueue(t, attemptProject, "after-diagnostic", "cli", 2, 1)
	_, err := f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false),
		"reject-diagnostic-finalization", id, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(0)})
	attemptCode(t, err, "review_conflict")
}

func TestUsableLookingPartialWithoutProcessExitStaysDiagnostic(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "cli", 0, 0, 1, "missing-exit-round-grant")
	_, id := recordPartialRoundCapture(t, f, true, false)
	if got := roundPendingCount(t, f, 2, "cli"); got != 0 {
		t.Fatalf("unproven process exit retained %d slots", got)
	}
	_, err := f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false),
		"reject-unproven-exit-finalization", id, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(0)})
	attemptCode(t, err, "review_conflict")
}

func TestInstalledV7PartialCreditRequiresSealedFinalization(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "cli", 0, 0, 1, "legacy-partial-round-grant")
	operation, evidence := recordPartialRoundCapture(t, f, true, true)
	adjudicationDecide(t, f, evidence, "reject-legacy-subset", 0, 0, "rejected")
	if _, err := f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false), "finalize-legacy-subset", evidence, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(1)}); err != nil {
		t.Fatal(err)
	}
	if got := roundRead(t, f, 2, "cli"); got.Used != 0 || got.Dry != 0 {
		t.Fatalf("new zero-accepted failed attempt supplied a dry round: %+v", got)
	}
	roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
		at := stamp()
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_round_completions(operation_id,evidence_id,project_id,pull_number,channel,epoch,ordinal,accepted,completed_at) VALUES(?,?,?,2,'cli',1,1,0,?)`, operation, evidence, attemptProject, at); err != nil {
			return err
		}
		c, err := readRoundRecord(ctx, tx, attemptProject, 2, "cli")
		if err != nil {
			return err
		}
		return writeRoundCompletionProgress(ctx, tx, &c, 0, at)
	})
	if err := ValidateRoundSnapshot(t.Context(), f.store.DB()); err == nil {
		t.Fatal("partial completion without installed boundary was accepted")
	}
	roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) SELECT ?,CAST(seq AS TEXT) FROM sqlite_sequence WHERE name='events'`, InstalledV7HostedCreditThroughKey)
		return err
	})
	roundSnapshotValid(t, f)
	if got := roundRead(t, f, 2, "cli"); got.Used != 1 || got.Dry != 1 {
		t.Fatalf("installed historical counters changed: %+v", got)
	}
}

func TestInstalledUncreditedHostedRecoveryKeepsFixIndependentOfCapacity(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "hosted", 0, 0, 1, "installed-bound-grant")
	anchor := attemptAnchor(attemptProject, 2)
	anchor.ParentSHA = anchor.BaseSHA
	a := hostedAdmissionAttempt(t, f, "installed-recovery-op", "hosted", 1, anchor)
	a, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "active", "posted", "101")
	if err != nil {
		t.Fatal(err)
	}
	hosted, _, review := hostedEvidenceMetadataFixture()
	hosted.ObservedBaseSHA = anchor.ParentSHA
	for i := range review.Findings {
		review.Findings[i].Title = "Retained historical finding"
		review.Findings[i].Detail = "Synthetic archived source"
		review.Findings[i].Severity = "medium"
	}
	digest := strings.Repeat("3", 64)
	captured, err := f.e.RecordReviewEvidence(t.Context(), attemptProject, a.ID, ReviewEvidenceInput{
		CaptureID: "review_capture_" + digest[:32], CaptureSHA256: digest, CaptureBytes: 1024,
		StartedAt:      time.Now().Add(-2 * time.Second).UTC().Format(time.RFC3339Nano),
		FinishedAt:     time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano),
		ExpectedAnchor: anchor, Review: review, Hosted: hosted,
	})
	if err != nil {
		t.Fatal(err)
	}
	evidence := captured.ID
	if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "historical-closed",
		2, "hosted", RoundControlRequest{ExpectedRevision: adjudicationRevision(1), Action: "close"}); err != nil {
		t.Fatal(err)
	}
	adjudicationComplete(t, f, a)
	// Stage the historical uncredited finalization before installing the old
	// binding and its retained recovery witness below.
	roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM review_round_operation_bindings WHERE operation_id=?`, a.OperationID)
		return err
	})
	adjudicationDecide(t, f, evidence, "accept-for-later-fix", 0, 0, "accepted")
	adjudicationDecide(t, f, evidence, "reject-extra-one", 1, 1, "rejected")
	adjudicationDecide(t, f, evidence, "reject-extra-two", 2, 2, "rejected")
	body, err := f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false),
		"historical-finalization", evidence, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(3)})
	adjudicationReceipt(t, body, err, evidence, "finalized", 4)
	// Reconstruct the installed row that the old writer could leave without
	// a native completion when the original recovery finalized in a closed lane.
	roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_round_operation_bindings VALUES(?, ?, 2, 'hosted', 1, 1)`, a.OperationID, attemptProject); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE review_operations SET reason='hosted_retained_evidence_recovered' WHERE id=?`, a.OperationID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) SELECT ?,CAST(seq AS TEXT) FROM sqlite_sequence WHERE name='events'`, InstalledV7HostedCreditThroughKey)
		return err
	})
	roundSnapshotValid(t, f)
	coverageFix(t, f, evidence, "report-installed-fix", 4, 0, "")
	if got := roundRead(t, f, 2, "hosted"); got.Used != 0 {
		t.Fatalf("historically uncredited recovery spent a round on fix: %+v", got)
	}
	if n := attemptCount(t, f.store, "SELECT count(*) FROM review_round_completions WHERE operation_id=?", a.OperationID); n != 0 {
		t.Fatal("historically uncredited recovery gained a native completion")
	}
	roundSnapshotValid(t, f)
}

func TestRoundPartialOccupancyStartsAtFailedLaneIndex(t *testing.T) {
	f := roundFixture(t)
	rows, err := f.store.DB().Query("EXPLAIN QUERY PLAN "+roundUnfinalizedPartialSQL, attemptProject, 2, 1, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var id, parent, unused int
	var detail string
	if !rows.Next() {
		t.Fatalf("missing partial occupancy plan: %v", rows.Err())
	}
	if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "SEARCH o USING INDEX review_round_operations_scope") ||
		!strings.Contains(detail, "project_id=? AND pull_number=? AND channel=? AND state=? AND id>?") {
		t.Fatalf("partial occupancy must first search the failed lane, got %s", detail)
	}
	for rows.Next() {
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "SCAN ") || strings.Contains(detail, "USE TEMP B-TREE") {
			t.Fatalf("unexpected scan or temporary sort: %s", detail)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
