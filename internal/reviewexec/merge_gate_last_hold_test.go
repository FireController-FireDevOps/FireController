package reviewexec

import (
	"strings"
	"testing"
	"time"
)

func TestMergeGateHoldShowsLastDecisionForSameHeadAndBase(t *testing.T) {
	f, attempt, evidence, plan := coverageFixture(t, 0, false)
	assessmentPolicy(t, f, 1, []string{"cli"})
	number := plan.Pull.Number
	scope := f.scope(t, attemptProject, f.admin, true)
	f.e.WatchMergeGate(attemptProject, "main")
	read := func(head, base string) string {
		t.Helper()
		return f.e.readMergeGateHolds(t.Context(), scope, map[int64]gateHoldPull{number: {head: head, base: base}})[number]
	}
	head := plan.Pull.HeadSHA
	check := func(state MergeGateState) {
		t.Helper()
		if err := f.e.MergeGateChecked(t.Context(), attemptProject, time.Now(), map[int64]MergeGateState{number: state}); err != nil {
			t.Fatal(err)
		}
	}
	const reason = "GitHub last tested merging it into an older main"
	check(MergeGateState{Head: head, Base: "main", Holding: reason})
	if got := read(head, "main"); got != "held: a review is running or queued" {
		t.Fatalf("live review hold: %q", got)
	}
	coverageFinalize(t, f, attempt, evidence, 0)
	if got := read(head, "main"); !strings.Contains(got, reason) {
		t.Fatalf("missing test merge hold: %q", got)
	}
	for _, got := range []string{read(strings.Repeat("f", 40), "main"), read("", "main"), read(head, "")} {
		if got != mergeGateHoldNextPass {
			t.Fatalf("unrelated comparison: %q", got)
		}
	}
	check(MergeGateState{Head: head, Base: "main", Refused: "CI failed"})
	if got := read(head, "main"); !strings.Contains(got, "CI failed") {
		t.Fatalf("refusal: %q", got)
	}
	check(MergeGateState{Head: head, Base: "main", Approved: true})
	if got := read(head, "main"); got != mergeGateHoldNextPass || strings.Contains(got, "posts on its next pass") {
		t.Fatalf("obsolete hold or promise: %q", got)
	}
}
