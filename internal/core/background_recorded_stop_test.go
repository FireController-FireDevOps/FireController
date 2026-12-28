package core

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestBackgroundWriteRecordedStopProvenance(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	private := errors.New("synthetic private detail")
	deploy := backupphase.DeployStop.With(private)
	caller := backupphase.CallerStop.With(private)
	timeout := backupphase.TimeoutStop.With(private)
	for _, tc := range []struct {
		name string
		err  error
		want backupphase.Stop
	}{
		{"deploy", deploy, backupphase.DeployStop},
		{"wrapped deploy", fmt.Errorf("synthetic wrapper: %w", deploy), backupphase.DeployStop},
		{"joined deploy", errors.Join(deploy, deploy), backupphase.DeployStop},
		{"earlier caller", caller, backupphase.CallerStop},
		{"earlier timeout", timeout, backupphase.TimeoutStop},
		{"with independent failure", errors.Join(deploy, private), backupphase.NoStop},
		{"wrapped independent failure", fmt.Errorf("synthetic wrapper: %w", errors.Join(deploy, private)), backupphase.NoStop},
		{"conflicting recorded stops", errors.Join(deploy, timeout), backupphase.NoStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := backgroundWriteError(ctx, tc.err)
			if stop := backupphase.Observe(ctx, got, IsClassifiedStorageCancellation); stop != tc.want {
				t.Fatalf("stop=%v want=%v; err=%v", stop, tc.want, got)
			}
			code := "overloaded"
			if tc.want == backupphase.NoStop {
				code = "storage_unavailable"
			}
			receiptCode(t, got, code)
			if errors.Is(got, private) || got.Error() == private.Error() {
				t.Fatal("raw callback error escaped")
			}
		})
	}
}
