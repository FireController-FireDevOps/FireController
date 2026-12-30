package client

import (
	"math"
	"testing"
)

func TestSubagentMutationReceiptState(t *testing.T) {
	const runID = "review_run_0123456789abcdef0123456789abcdef"
	const otherID = "review_run_1123456789abcdef0123456789abcdef"
	for _, tt := range []struct {
		name, requested, expectedID string
		minimum                     int64
		receipt                     SubagentReceipt
		want                        bool
	}{
		{"updated", "updated", runID, 17, SubagentReceipt{ID: runID, State: "updated", Revision: 23}, true},
		{"updated next revision", "updated", runID, 17, SubagentReceipt{ID: runID, State: "updated", Revision: 18}, true},
		{"updated same revision", "updated", runID, 17, SubagentReceipt{ID: runID, State: "updated", Revision: 17}, false},
		{"updated stale revision", "updated", runID, 17, SubagentReceipt{ID: runID, State: "updated", Revision: 16}, false},
		{"unchanged", "updated", runID, 17, SubagentReceipt{ID: runID, State: "unchanged", Revision: 17}, true},
		{"unchanged newer", "updated", runID, 17, SubagentReceipt{ID: runID, State: "unchanged", Revision: 23}, true},
		{"unchanged different ID", "updated", runID, 17, SubagentReceipt{ID: otherID, State: "unchanged", Revision: 17}, false},
		{"unchanged invalid ID", "updated", runID, 17, SubagentReceipt{State: "unchanged", Revision: 17}, false},
		{"unchanged stale revision", "updated", runID, 17, SubagentReceipt{ID: runID, State: "unchanged", Revision: 16}, false},
		{"unchanged invalid revision", "updated", runID, 17, SubagentReceipt{ID: runID, State: "unchanged", Revision: math.MaxInt64}, false},
		{"recorded", "recorded", "", 0, SubagentReceipt{ID: runID, State: "recorded", Revision: 1}, true},
		{"unchanged record", "recorded", "", 0, SubagentReceipt{ID: runID, State: "unchanged", Revision: 1}, false},
		{"updated record", "recorded", "", 0, SubagentReceipt{ID: runID, State: "updated", Revision: 1}, false},
		{"unknown update", "updated", runID, 17, SubagentReceipt{ID: runID, State: "other", Revision: 17}, false},
		{"recorded update", "updated", runID, 17, SubagentReceipt{ID: runID, State: "recorded", Revision: 17}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := validSubagentMutationReceipt(tt.receipt, tt.requested, tt.expectedID, tt.minimum, nil); got != tt.want {
				t.Fatalf("receipt accepted=%v, want %v", got, tt.want)
			}
		})
	}
}

func TestSubagentUpdatedSameRevisionOnlyForFinalizeAlone(t *testing.T) {
	const id = "review_run_0123456789abcdef0123456789abcdef"
	rev := int64(17)
	out := SubagentReceipt{ID: id, State: "updated", Revision: rev}
	for _, tc := range []struct {
		name    string
		request SubagentUpdateRequest
		want    bool
	}{
		{"finalize only", SubagentUpdateRequest{Finalize: true}, true},
		{"decision", SubagentUpdateRequest{Finalize: true, Decisions: []SubagentDecisionInput{{Disposition: "accepted", Reason: "checked"}}}, false},
		{"fix", SubagentUpdateRequest{Finalize: true, Fixes: []SubagentFixInput{{Finding: 0}}}, false},
		{"retime", SubagentUpdateRequest{Finalize: true, Retime: &SubagentRetimeInput{Reason: "adjust time"}}, false},
	} {
		tc.request.ExpectedRevision = &rev
		if got := validSubagentMutationReceipt(out, "updated", id, rev, tc.request); got != tc.want {
			t.Errorf("%s accepted=%v, want %v", tc.name, got, tc.want)
		}
	}
}
