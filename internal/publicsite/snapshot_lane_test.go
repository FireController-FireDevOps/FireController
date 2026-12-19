package publicsite

import "testing"

func TestRetainedLaneHeadlineUsesItsProgressCardStatus(t *testing.T) {
	cards := []Card{
		{Title: "Build", Status: "blocked"},
		{Title: "Before second build", Status: "active"},
		{Title: "Build", Status: "active"},
		{Title: "Verify", Status: "completed"},
	}
	for _, tc := range []struct {
		name       string
		status     string
		milestones []string
		want       bool
	}{
		{"same retained status", "blocked", []string{"Build"}, true},
		{"one title but wrong retained status", "blocked", []string{"Verify"}, false},
		{"later matching duplicate", "active", []string{"Build", "Verify"}, true},
		{"later duplicate cannot claim preceding milestone", "active", []string{"Build", "Before second build"}, false},
		{"repeated titles remain distinct occurrences", "blocked", []string{"Build", "Build", "Verify"}, true},
		{"idle", "idle", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lane := WorkerLane{Status: tc.status, Milestones: tc.milestones}
			if got := orderedLaneSubsequence(lane, cards); got != tc.want {
				t.Fatalf("orderedLaneSubsequence(%v) = %v, want %v", lane, got, tc.want)
			}
		})
	}
}
