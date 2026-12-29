package client

import (
	"strings"
	"testing"
)

func TestHostedReviewActionExplainsSnapshotAndCursorWait(t *testing.T) {
	action := HostedReviewAction(17, true)
	for _, want := range []string{
		"reviews watch --pr 17",
		"snapshot",
		"event_cursor",
		"reviews watch --pr 17 --after EVENT_CURSOR",
		"wait_for_reviews",
		"after",
		"same filters",
	} {
		if !strings.Contains(action, want) {
			t.Errorf("missing %q in guidance: %s", want, action)
		}
	}
	if HostedReviewAction(0, true) != "" || HostedReviewAction(17, false) != "" {
		t.Fatal("invented Hosted activity guidance without a running PR review")
	}
}

func TestOwnPendingFixesActionIncludesCompletedOperationHistory(t *testing.T) {
	action := OwnPendingFixesAction(17, 1, []OwnFindingRef{{EvidenceID: "review_evidence_" + strings.Repeat("1", 32), Finding: 2}})
	for _, want := range []string{
		"reviews operations --pr 17 --all",
		"review_operations_list",
		`status: "all"`,
		"completed",
		"page as needed",
	} {
		if !strings.Contains(action, want) {
			t.Errorf("missing %q in guidance: %s", want, action)
		}
	}
	if OwnPendingFixesAction(17, 0, nil) != "" {
		t.Fatal("invented pending fixes")
	}
}
