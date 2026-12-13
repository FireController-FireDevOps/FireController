package reviewexec

import (
	"slices"
	"testing"
)

func TestMergeGateUsesLaneCompletionAcrossComparisonChanges(t *testing.T) {
	f, attempt, evidence, plan := coverageFixture(t, 0, false)
	assessmentPolicy(t, f, 1, []string{"cli"})
	number := plan.Pull.Number
	project, err := f.e.MergeGateProject(t.Context(), attemptProject)
	if err != nil {
		t.Fatal(err)
	}
	assertReasons := func(number int64, want ...string) {
		t.Helper()
		got, err := f.e.MergeGateReviewReasons(t.Context(), project, number)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("merge gate reasons %v, want %v: %v", got, want, err)
		}
	}
	assertReasons(number, "review_operation_pending")
	coverageFinalize(t, f, attempt, evidence, 0)
	assertReasons(number)

	grant := roundGrant(t, f, number, "cli", 0, 1, 1, "gate-review-grant")
	assertReasons(number, "review_rounds_pending")
	_, err = f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "gate-close-lane", number, "cli",
		RoundControlRequest{ExpectedRevision: &grant.Revision, Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	assertReasons(number)

	const other = 4
	assertReasons(other, "review_rounds_pending")
	assertReasons(3, "review_configuration_changed")
	zero := int64(0)
	_, err = f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "gate-close-unreviewed-lane", other, "cli",
		RoundControlRequest{ExpectedRevision: &zero, Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	assertReasons(other)

	assessmentPolicy(t, f, 2, []string{"cli", "hosted"})
	assertReasons(number, "review_configuration_changed")
}
