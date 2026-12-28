package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestBackgroundWriteRawDeadlineProvenance(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	private := errors.New("synthetic independent failure")
	for _, tc := range []struct {
		name string
		err  error
		want backupphase.Stop
	}{
		{"raw deadline", context.DeadlineExceeded, backupphase.TimeoutStop},
		{"wrapped deadline", fmt.Errorf("private wrapper: %w", context.DeadlineExceeded), backupphase.TimeoutStop},
		{"unanimous deadline join", errors.Join(context.DeadlineExceeded, context.DeadlineExceeded), backupphase.TimeoutStop},
		{"deadline with independent failure", errors.Join(context.DeadlineExceeded, private), backupphase.NoStop},
		{"conflicting cancellation and deadline", errors.Join(context.DeadlineExceeded, context.Canceled), backupphase.NoStop},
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
			if errors.Is(got, private) || got.Error() == private.Error() {
				t.Fatal("raw independent failure escaped")
			}
		})
	}
}

func TestBackgroundWriteDeadlineBeforeCommit(t *testing.T) {
	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "source"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	deadline, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	callbackEntered := false
	commitStarted, err := store.BackgroundWriteCommitStarted(deadline, func(ctx context.Context, tx *sql.Tx) error {
		callbackEntered = true
		<-ctx.Done()
		return nil
	})
	if !callbackEntered || commitStarted {
		t.Fatalf("callback ran=%v commit started=%v", callbackEntered, commitStarted)
	}
	receiptCode(t, err, "overloaded")
	if stop := backupphase.Observe(t.Context(), err, IsClassifiedStorageCancellation); stop != backupphase.TimeoutStop {
		t.Fatalf("stop=%v want timeout err=%v", stop, err)
	}
}
