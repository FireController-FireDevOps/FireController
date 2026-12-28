package core

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestBackgroundWriteClassifiedStopConsensus(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	caller := backupphase.CallerStop.With(storageError(context.Canceled))
	deploy := backupphase.DeployStop.With(storageError(context.Canceled))
	timeout := backupphase.TimeoutStop.With(storageError(context.DeadlineExceeded))
	for _, tc := range []struct {
		name string
		err  error
		want backupphase.Stop
	}{
		{"same deploy", errors.Join(deploy, deploy), backupphase.DeployStop},
		{"same caller", errors.Join(caller, caller), backupphase.CallerStop},
		{"same timeout", errors.Join(timeout, timeout), backupphase.TimeoutStop},
		{"conflicting caller and deploy", errors.Join(caller, deploy), backupphase.NoStop},
		{"wrapped conflicting caller and deploy", fmt.Errorf("wrapped: %w", errors.Join(caller, deploy)), backupphase.NoStop},
		{"conflicting caller and timeout", errors.Join(caller, timeout), backupphase.NoStop},
		{"recorded caller and independently classified cancellation", errors.Join(caller, storageError(context.Canceled)), backupphase.NoStop},
		{"with independent failure", errors.Join(deploy, storageError(nil)), backupphase.NoStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := backgroundWriteError(ctx, tc.err)
			if stop := backupphase.Observe(ctx, got, IsClassifiedStorageCancellation); stop != tc.want {
				t.Fatalf("stop=%v want=%v err=%v", stop, tc.want, got)
			}
			code := "overloaded"
			if tc.want == backupphase.NoStop {
				code = "storage_unavailable"
			}
			receiptCode(t, got, code)
		})
	}
}
