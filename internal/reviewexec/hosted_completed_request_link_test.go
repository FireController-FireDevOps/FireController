package reviewexec

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestCompletedHostedRequestLinkPreservesLedgerReferenceOnly(t *testing.T) {
	h, anchor, review := hostedEvidenceMetadataFixture()
	anchor.RepositoryID = 1
	anchor.Repository = "example/project"
	anchor.PullNumber = 2
	anchor.CandidateSHA = strings.Repeat("d", 40)
	anchor.BaseRef = "develop"
	anchor.PatchSHA256 = strings.Repeat("e", 64)
	anchor.ObservedAt = "2026-01-01T00:00:00Z"
	for i := range review.Findings {
		review.Findings[i].Title = "Review note"
		review.Findings[i].Detail = "Retain the ordinary item."
		review.Findings[i].Severity = "low"
	}
	operation := Operation{
		ID: "review_operation_" + strings.Repeat("a", 32), ProjectID: "project_example",
		AttemptID: "review_attempt_" + strings.Repeat("b", 32),
		HeadSHA:   anchor.CandidateSHA, PullNumber: anchor.PullNumber, Channel: "hosted",
		State: "completed", CapabilityFingerprint: strings.Repeat("c", 64),
	}
	intent, err := reviewprovider.HostedTriggerBody(reviewprovider.HostedTriggerIntent{
		OperationID: operation.ID, AttemptID: operation.AttemptID, HeadSHA: operation.HeadSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	attempt := Attempt{
		ID: operation.AttemptID, ProjectID: operation.ProjectID, OperationID: operation.ID,
		Provider: "coderabbit", Account: "example", State: "completed", Anchor: &anchor,
		Intent: intent, ExternalID: "101",
	}
	digest := strings.Repeat("f", 64)
	e := ReviewEvidence{
		ID: "review_evidence_" + strings.Repeat("1", 32), AttemptID: attempt.ID,
		OperationID: operation.ID, ProjectID: operation.ProjectID, CapabilityFingerprint: operation.CapabilityFingerprint,
		Anchor: anchor, RecordedAt: "2026-01-01T00:00:03Z",
		Capture: ReviewEvidenceInput{
			CaptureID: "review_capture_" + digest[:32], CaptureSHA256: digest, CaptureBytes: 100,
			StartedAt: "2026-01-01T00:00:01Z", FinishedAt: "2026-01-01T00:00:02Z",
			ExpectedAnchor: anchor, Review: review, Hosted: h,
		},
	}
	link, ok := completedHostedRequestLink(attempt, operation, e)
	if !ok || link.EvidenceID != e.ID || link.TriggerCommentID != h.TriggerCommentID ||
		link.CaptureID != e.Capture.CaptureID || link.Anchor != anchor {
		t.Fatal("exact retained reference not preserved")
	}
	operation.State = "active"
	if _, ok := completedHostedRequestLink(attempt, operation, e); ok {
		t.Fatal("unfinished operation returned a historical completion reference")
	}
}
