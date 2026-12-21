package reviewexec

import "testing"

func TestPredecessorHoldReasonKeepsLocalReason(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{"review_evidence_pending", "review_evidence_pending"},
		{"", "parent_not_complete"},
	} {
		if got := predecessorHoldReason(tc.reason); got != tc.want {
			t.Errorf("predecessorHoldReason(%q) = %q, want %q", tc.reason, got, tc.want)
		}
	}
}
