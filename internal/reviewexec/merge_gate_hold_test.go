package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// A missing or pending gate check is explained from the same review reasons
// the gate evaluates, so a CI wait never shows a bare missing check.
func TestMergeGateHoldExplainsTheGatesReviewReasons(t *testing.T) {
	f, attempt, evidence, plan := coverageFixture(t, 0, false)
	assessmentPolicy(t, f, 1, []string{"cli"})
	number := plan.Pull.Number
	hold := func(number int64) string {
		t.Helper()
		var got string
		if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			got, err = f.e.mergeGateHold(ctx, tx, attemptProject, number, gateHoldPull{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := hold(number); got != "held: a review is running or queued" {
		t.Fatalf("running review: %q", got)
	}
	coverageFinalize(t, f, attempt, evidence, 0)
	if got := hold(number); got != mergeGateHoldNextPass {
		t.Fatalf("settled review: %q", got)
	}
	roundGrant(t, f, number, "cli", 0, 1, 1, "gate-hold-grant")
	if got := hold(number); got != "held: required reviews are still due" {
		t.Fatalf("rounds due: %q", got)
	}
	if got := hold(3); got != mergeGateHoldUnqueued {
		t.Fatalf("unqueued PR: %q", got)
	}
	holds := f.e.readMergeGateHolds(t.Context(), f.scope(t, attemptProject, f.admin, true), map[int64]gateHoldPull{number: {}, 3: {}})
	if holds[number] != "held: required reviews are still due" || holds[3] != mergeGateHoldUnqueued {
		t.Fatalf("batched holds %v", holds)
	}
}

// The gate never assesses a PR based on another PR's branch, so its hold says
// to change the base, not to wait for a pass that will not come.
func TestMergeGateHoldTellsAStackedPRToChangeItsBase(t *testing.T) {
	f, attempt, evidence, plan := coverageFixture(t, 0, false)
	assessmentPolicy(t, f, 1, []string{"cli"})
	number := plan.Pull.Number
	scope := f.scope(t, attemptProject, f.admin, true)
	hold := func(pull gateHoldPull) string {
		t.Helper()
		return f.e.readMergeGateHolds(t.Context(), scope, map[int64]gateHoldPull{number: pull})[number]
	}
	const stacked = "the merge gate only assesses PRs based on main, and this one is based on stack/parent: once the PRs below it have merged, change its base to main"
	child := gateHoldPull{base: "stack/parent", delivery: "main"}
	if got := hold(child); got != stacked+"; also held: a review is running or queued" {
		t.Fatalf("stacked PR under review: %q", got)
	}
	coverageFinalize(t, f, attempt, evidence, 0)
	if got := hold(child); got != stacked {
		t.Fatalf("settled stacked PR: %q", got)
	}
	if got := hold(gateHoldPull{base: "main", delivery: "main"}); got != mergeGateHoldNextPass {
		t.Fatalf("front PR: %q", got)
	}
}

// A readiness read does not carry the default branch, so the one kept with the
// PR's last source read counts.
func TestMergeGateHoldReadsTheStoredDefaultBranch(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	hold := func() string {
		return f.e.readMergeGateHolds(t.Context(), f.scope(t, attemptProject, f.admin, true), map[int64]gateHoldPull{2: {base: "stack/parent"}})[2]
	}
	stacked := mergeGateHoldStacked("stack/parent", "main")
	if got := hold(); got == "" || strings.HasPrefix(got, stacked) {
		t.Fatalf("unknown default branch: %q", got)
	}
	p := lifecyclePull(2)
	publishPRDebtPull(t, f, reviews.PullInput{Number: 2, Title: "Child", HeadSHA: p.HeadSHA, BaseSHA: p.BaseSHA, BaseRef: "stack/parent", State: "open",
		Branches: &reviews.PullBranches{HeadRepositoryID: 801, HeadRef: "child", DeliveryRef: "main"}}, "pending")
	if got := hold(); !strings.HasPrefix(got, stacked) {
		t.Fatalf("stored default branch: %q", got)
	}
}

func TestGateUnsettled(t *testing.T) {
	for _, test := range []struct {
		context, state string
		want           bool
	}{
		{"FireController review gate", "unproven", true},
		{"firecontroller review gate", "pending", true},
		{"FireController review gate", "failed", true},
		{"FireController review gate", "satisfied", false},
		{"validate", "unproven", false},
	} {
		if got := gateUnsettled(test.context, test.state); got != test.want {
			t.Errorf("%s/%s: %v", test.context, test.state, got)
		}
	}
	for _, reason := range []string{"review_rounds_pending", "review_evidence_pending", HostedFindingsMissingReason, "review_operation_pending", "routed_findings_pending", "source_obligations_pending"} {
		text, _ := MergeGateHoldText([]string{reason, "author_commits_unchecked"})
		if status := "Held: PR #99999 — " + text + "."; len(status) > 140 || !strings.HasSuffix(text, ", its commits are still being checked") {
			t.Errorf("%s: the status is %d long: %q", reason, len(status), status)
		}
	}
	if text, failed := MergeGateHoldText([]string{"review_rounds_pending", "routed_findings_pending"}); text != "required reviews are still due, findings sent here from other PRs still need dealing with" || !failed {
		t.Fatalf("%q %v", text, failed)
	}
}
