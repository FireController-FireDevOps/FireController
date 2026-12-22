package reviewexec

import (
	"context"
	"database/sql"
	"testing"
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
			got, err = f.e.mergeGateHold(ctx, tx, attemptProject, number, "")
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
	holds := f.e.readMergeGateHolds(t.Context(), f.scope(t, attemptProject, f.admin, true), map[int64]string{number: "", 3: ""})
	if holds[number] != "held: required reviews are still due" || holds[3] != mergeGateHoldUnqueued {
		t.Fatalf("batched holds %v", holds)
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
	if text, failed := MergeGateHoldText([]string{"review_rounds_pending", "routed_findings_pending"}); text != "required reviews are still due, routed findings are waiting" || !failed {
		t.Fatalf("%q %v", text, failed)
	}
}
