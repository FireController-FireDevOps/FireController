package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestBackgroundWriteUnmatchedFailureRedaction(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	private := errors.New("synthetic private sentinel")
	canceled := storageError(context.Canceled)
	deadline := storageError(context.DeadlineExceeded)
	busy := storageError(storageTestCode(5))
	public := Fail("forbidden", "Permission denied.", 403)
	for _, tc := range []struct {
		name     string
		err      error
		wantCode string
		wantStop backupphase.Stop
	}{
		{"plain independent", private, "storage_unavailable", backupphase.NoStop},
		{"wrapped independent", fmt.Errorf("synthetic private wrapper: %w", private), "storage_unavailable", backupphase.NoStop},
		{"classified cancellation joined independent", errors.Join(canceled, private), "storage_unavailable", backupphase.NoStop},
		{"wrapped nested marker", fmt.Errorf("synthetic private wrapper: %w", errors.Join(private, fmt.Errorf("marker: %w", canceled))), "storage_unavailable", backupphase.NoStop},
		{"classified deadline joined independent", errors.Join(deadline, private), "storage_unavailable", backupphase.NoStop},
		{"conflicting classified markers", errors.Join(canceled, deadline), "storage_unavailable", backupphase.NoStop},
		{"busy marker before mixed cancellation", errors.Join(busy, canceled, private), "storage_unavailable", backupphase.NoStop},
		{"only independent busy marker", busy, "overloaded", backupphase.NoStop},
		{"public domain error", public, "forbidden", backupphase.NoStop},
		{"wrapped public domain error", fmt.Errorf("synthetic private wrapper: %w", public), "forbidden", backupphase.NoStop},
		{"mixed public and independent", errors.Join(public, private), "storage_unavailable", backupphase.NoStop},
		{"only classified cancellation", canceled, "overloaded", backupphase.DeployStop},
		{"unanimous classified cancellation", errors.Join(canceled, canceled), "overloaded", backupphase.DeployStop},
		{"only classified deadline", deadline, "overloaded", backupphase.TimeoutStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := backgroundWriteError(ctx, tc.err)
			if got == nil || errors.Is(got, private) || strings.Contains(got.Error(), "synthetic private") {
				t.Fatalf("unsanitized callback result: %v", got)
			}
			if stop := backupphase.Observe(ctx, got, IsClassifiedStorageCancellation); stop != tc.wantStop {
				t.Fatalf("stop=%v want=%v err=%v", stop, tc.wantStop, got)
			}
			receiptCode(t, got, tc.wantCode)
		})
	}
}

func TestBackgroundWriteCallbackCancellationDoesNotLeakIndependentFailure(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("mixed=%v", mixed), func(t *testing.T) {
			fixture := &writeBoundaryFixture{}
			db := sql.OpenDB(writeBoundaryConnector{fixture})
			t.Cleanup(func() { _ = db.Close() })
			store := &Store{writer: db, admission: make(chan struct{}, 1)}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			private := errors.New("synthetic private callback")
			started, got := store.BackgroundWriteCommitStarted(ctx, func(context.Context, *sql.Tx) error {
				cancel(backupphase.ErrCancelledByDeploy)
				if mixed {
					return errors.Join(storageError(context.Canceled), private)
				}
				return private
			})
			if started || fixture.commits.Load() != 0 {
				t.Fatal("callback error must prevent commit")
			}
			if got == nil || errors.Is(got, private) || strings.Contains(got.Error(), "synthetic private") {
				t.Fatalf("unsanitized callback result: %v", got)
			}
			if stop := backupphase.Observe(ctx, got, IsClassifiedStorageCancellation); stop != backupphase.NoStop {
				t.Fatalf("independent failure became stop=%v", stop)
			}
			receiptCode(t, got, "storage_unavailable")
		})
	}
}

func TestBackgroundWriteLiveContextPreservesNonStopContract(t *testing.T) {
	private := errors.New("synthetic private sentinel")
	if got := backgroundWriteError(t.Context(), private); got != private {
		t.Fatal("ordinary uncanceled callback error contract changed")
	}
	got := backgroundWriteError(t.Context(), errors.Join(storageError(context.Canceled), private))
	if got == nil || errors.Is(got, private) || strings.Contains(got.Error(), "synthetic private") {
		t.Fatalf("unsanitized mixed result: %v", got)
	}
	if stop := backupphase.Observe(t.Context(), got, IsClassifiedStorageCancellation); stop != backupphase.NoStop {
		t.Fatalf("mixed result became stop=%v", stop)
	}
	receiptCode(t, got, "storage_unavailable")
}
