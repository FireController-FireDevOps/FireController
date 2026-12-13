package reviewexec

import (
	"slices"
	"strings"
	"testing"
)

func TestMergeGateUsesLaneCompletionAcrossComparisonChanges(t *testing.T) {
	f, attempt, evidence, plan := coverageFixture(t, 0, false)
	assessmentPolicy(t, f, 1, []string{"cli"})
	readiness := false
	plan.Pull.IsDraft = &readiness
	project, err := f.e.MergeGateProject(t.Context(), attemptProject)
	if err != nil {
		t.Fatal(err)
	}
	assertReasons := func(plans []SourcePlan, want ...string) {
		t.Helper()
		got, err := f.e.MergeGateReviewReasons(t.Context(), project, plans)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("merge gate reasons %v, want %v: %v", got, want, err)
		}
	}
	assertReasons([]SourcePlan{plan}, "review_operation_pending")
	coverageFinalize(t, f, attempt, evidence, 0)
	assertReasons([]SourcePlan{plan})

	moved := plan
	moved.Pull.HeadSHA = strings.Repeat("e", 40)
	moved.Pull.BaseSHA = strings.Repeat("f", 40)
	moved.ParentSHA = moved.Pull.BaseSHA
	assertReasons([]SourcePlan{moved})

	grant := roundGrant(t, f, plan.Pull.Number, "cli", 0, 1, 1, "gate-review-grant")
	assertReasons([]SourcePlan{moved}, "review_rounds_pending")
	_, err = f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "gate-close-lane", plan.Pull.Number, "cli",
		RoundControlRequest{ExpectedRevision: &grant.Revision, Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	assertReasons([]SourcePlan{moved})

	other := plan
	other.Pull.Number = 4
	assertReasons([]SourcePlan{moved, other}, "review_rounds_pending")
	zero := int64(0)
	_, err = f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "gate-close-unreviewed-lane", other.Pull.Number, "cli",
		RoundControlRequest{ExpectedRevision: &zero, Action: "close"})
	if err != nil {
		t.Fatal(err)
	}
	assertReasons([]SourcePlan{moved, other})

	assessmentPolicy(t, f, 2, []string{"cli", "hosted"})
	assertReasons([]SourcePlan{plan}, "review_configuration_changed")
}
