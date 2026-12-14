package reviewexec

import (
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/reviewprovider"
)

func TestFinalizedUsablePartialKeepsArchiveAndRoundAuthorityAligned(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "cli", 0, 0, 1, "partial-round-grant")
	receipt := f.enqueue(t, attemptProject, "partial-round-op", "cli", 2, 1)
	roundBind(t, f, receipt.ID)
	a := f.start(t, attemptProject, receipt)
	anchor := attemptAnchor(attemptProject, 2)
	anchor.ParentSHA = anchor.BaseSHA
	var err error
	a, err = f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, anchor, "")
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("12", 32)
	evidence, err := f.e.RecordReviewEvidence(t.Context(), attemptProject, a.ID, ReviewEvidenceInput{
		CaptureID: "review_capture_" + digest[:32], CaptureSHA256: digest, CaptureBytes: 1024,
		StartedAt:      time.Now().Add(-2 * time.Second).UTC().Format(time.RFC3339Nano),
		FinishedAt:     time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano),
		ExpectedAnchor: anchor,
		Review: reviewprovider.ParsedReview{Outcome: "failed", ReviewedFiles: []string{"checked.go"}, Findings: []reviewprovider.ParsedFinding{
			{Title: "Retained finding", Detail: "Reviewed path", Severity: "high", Path: "checked.go"},
		}, ReportedFindings: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "failed", "coverage_partial", ""); err != nil {
		t.Fatal(err)
	}
	publish := func() {
		t.Helper()
		if _, err = f.e.PublishEvidence(t.Context(), attemptProject, evidence.ID, cliPublicationPull(2)); err != nil {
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
	adjudicationDecide(t, f, evidence.ID, "settle-subset", 0, 0, "accepted")
	if got := roundRead(t, f, 2, "cli"); got.Used != 0 {
		t.Fatalf("unfinalized partial spent a round: %+v", got)
	}
	if _, err = f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false), "finalize-subset", evidence.ID, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(1)}); err != nil {
		t.Fatal(err)
	}
	publish()
	if got := roundRead(t, f, 2, "cli"); got.Used != 1 || got.Dry != 0 || roundPendingCount(t, f, 2, "cli") != 0 {
		t.Fatalf("settled partial round = %+v", got)
	}
	detail := cliPublicationDetail(t, f, 2, evidence.ID)
	if !detail.Run.Finalized || detail.Run.Complete || detail.Run.Attributable || detail.Run.Accepted != 1 {
		t.Fatalf("partial archive facts = %+v", detail.Run)
	}
	if got := attemptCount(t, f.store, "SELECT count(*) FROM review_comparison_proofs WHERE operation_id=?", receipt.ID); got != 0 {
		t.Fatal("partial earned full comparison proof")
	}
	if err = ValidateRoundSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal(err)
	}
}
