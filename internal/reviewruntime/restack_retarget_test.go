package reviewruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A merged-parent restack retargets just before its push so the push runs CI
// on the new base: never when admission is refused, and a failed retarget
// stops the push.
func TestRetargetBeforePushOrdersAdmissionRetargetAndPush(t *testing.T) {
	refused := errors.New("retarget refused")
	for _, tc := range []struct {
		name          string
		admit         func(context.Context) bool
		retargetErr   error
		wantPush      bool
		wantRetargets int
	}{
		{name: "admitted", admit: func(context.Context) bool { return true }, wantPush: true, wantRetargets: 1},
		{name: "no admission check", wantPush: true, wantRetargets: 1},
		{name: "admission refused", admit: func(context.Context) bool { return false }},
		{name: "retarget fails", retargetErr: refused, wantRetargets: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retargets := 0
			var failed error
			push := retargetBeforePush(tc.admit, func(context.Context) error {
				retargets++
				return tc.retargetErr
			}, &failed)(context.Background())
			if push != tc.wantPush || retargets != tc.wantRetargets || !errors.Is(failed, tc.retargetErr) {
				t.Fatalf("push=%v retargets=%d failed=%v, want push=%v retargets=%d failed=%v", push, retargets, failed, tc.wantPush, tc.wantRetargets, tc.retargetErr)
			}
		})
	}
}

type restackParents struct {
	open        reviewprovider.Pull
	err         error
	closedReads int
}

func (r *restackParents) ParentPull(context.Context, string, string) (reviewprovider.Pull, error) {
	return r.open, r.err
}

func (r *restackParents) MergedParentPull(context.Context, string, string) (reviewprovider.Pull, bool, error) {
	r.closedReads++
	return reviewprovider.Pull{Number: 1, Merged: true}, true, nil
}

func TestRestackUsesMergedHistoryOnlyAfterProvenAbsence(t *testing.T) {
	for _, failure := range []error{reviewprovider.ErrParentAmbiguous, context.DeadlineExceeded} {
		r := &restackParents{err: failure}
		if _, found, err := restackParent(t.Context(), r, "owner/repo", "stack"); found || !errors.Is(err, failure) || r.closedReads != 0 {
			t.Fatalf("unresolved parent used merged history: found=%v err=%v reads=%d", found, err, r.closedReads)
		}
	}
	r := &restackParents{open: reviewprovider.Pull{State: "open", Number: 2, HeadRef: "stack"}}
	if p, found, err := restackParent(t.Context(), r, "owner/repo", "stack"); !found || err != nil || p.Number != 2 || r.closedReads != 0 {
		t.Fatalf("missed open parent: %d %v %v", p.Number, found, err)
	}
	r.open = reviewprovider.Pull{}
	if p, found, err := restackParent(t.Context(), r, "owner/repo", "stack"); !found || err != nil || p.Number != 1 || r.closedReads != 1 {
		t.Fatalf("missed merged parent: %d %v %v", p.Number, found, err)
	}
}
