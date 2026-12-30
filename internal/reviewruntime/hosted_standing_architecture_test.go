package reviewruntime

import (
	"strings"
	"testing"
)

// A run that publishes only its standing summary with architecture findings
// (FireController #170, 12 Dec 2026) is retained as completed evidence with
// those PR-level findings, instead of waiting for a review that never comes.
func TestRetainHostedStandingArchitectureFindings(t *testing.T) {
	f, record := runtimeStandingFixture(t, nil, nil)
	body := record.Snapshot.IssueComments[1].Body
	body = strings.Replace(body, "<!-- recent_review_start -->\nNo actionable comments were generated in the recent review. 🎉\n", "<!-- recent_review_status_start -->\n\nArchitecture findings still apply to this revision. See Security Architecture Review.\n\n<!-- recent_review_status_end -->\n<!-- recent_review_start -->\n", 1)
	body += "\n<details>\n<summary><strong>Security architecture risk:</strong> High</summary>\n<dl>\n<dd>\n<br>\n\n<!-- architecture_review_start -->\n\n**Architecture findings**\n- **Major · security · observed:** A valid session can outlive its deadline.\n- **Minor · reliability · observed:** Compatibility is one-way.\n\n<!-- architecture_review_end -->\n\n</dd>\n</dl>\n</details>"
	record.Snapshot.IssueComments[1].Body = body
	result, err := RetainHosted(t.Context(), f.captures, f.f.engine, f.a, record)
	if err != nil || !result.Complete || result.Reason != "capture_recorded" {
		t.Fatalf("standing architecture not recorded: %+v %v", result, err)
	}
	evidence, err := f.f.engine.ReadReviewEvidence(t.Context(), f.f.scopeWithAccess(t, f.f.reader, false, "read"), result.Receipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	h, findings := evidence.Capture.Hosted, evidence.Capture.Review.Findings
	if h == nil || h.StandingSummary == nil || len(h.Sources) != 2 || len(findings) != 2 || findings[0].Severity != "high" || findings[0].Path != "" || h.Sources[0].Kind != "architecture" || h.Sources[0].CommentID != 501 || !strings.Contains(findings[1].Detail, "one-way") {
		t.Fatal("architecture findings lost", h, findings)
	}
}
