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

func TestRetainedWorkerLanesUseSeparateSelectedOccurrences(t *testing.T) {
	lanes := []WorkerLane{
		{Label: "First worker", Milestones: []string{"Build"}},
		{Label: "Second worker", Milestones: []string{"Build", "Verify"}},
		{Label: "Idle worker", Milestones: []string{}},
	}
	first := Card{Key: "first", Title: "Build"}
	second := Card{Key: "second", Title: "Build"}
	third := Card{Key: "third", Title: "Verify"}
	if !retainedLaneTitlesFit(lanes, []Card{first, second, third}) {
		t.Fatal("distinct selected jobs that share a title should fit")
	}
	if retainedLaneTitlesFit(lanes, []Card{first, third}) {
		t.Fatal("one selected occurrence cannot populate two worker lanes")
	}
	first.Status, second.Status = "active", "blocked"
	lanes[0].Status, lanes[1].Status = "active", "active"
	if retainedLaneTitlesFit(lanes, []Card{first, second, third}) {
		t.Fatal("two active headlines claimed one active job")
	}
	lanes[1].Status = "blocked"
	if !retainedLaneTitlesFit(lanes, []Card{first, second, third}) {
		t.Fatal("separate active and blocked jobs should fit")
	}
}
