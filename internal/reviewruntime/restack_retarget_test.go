package reviewruntime

import (
	"context"
	"errors"
	"testing"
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
