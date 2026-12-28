package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestManagedValidationDeployCancellation(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	if err := m.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, err := ReadStoreStatus(t.Context(), m.store)
	if err != nil || before.LastSuccess == nil {
		t.Fatal(before, err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	// The existing synchronous phase diagnostic lets us stop actual creation
	// at the foreign-key boundary, not a replacement for the create function.
	installDiagnosticHandler(t, slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == "phase" && a.Value.String() == string(validationForeignKeys) {
			cancel(backupphase.ErrCancelledByDeploy)
		}
		return a
	}}))
	err = m.attempt(ctx)
	if context.Cause(ctx) != backupphase.ErrCancelledByDeploy {
		t.Fatal("foreign-key boundary not reached")
	}
	got, readErr := ReadStoreStatus(t.Context(), m.store)
	if readErr != nil || got.LastAttempt == nil || got.LastSuccess == nil || *got.LastSuccess != *before.LastSuccess {
		t.Fatal(got, readErr)
	}
	if !errors.Is(err, errDeployCancelled) || got.LastAttempt.State != backupphase.CancelledByDeploy || got.LastAttempt.Reason != "" {
		t.Fatalf("pure validation stop not retryable: %+v %v", got.LastAttempt, err)
	}
}

func TestManagedWrappedStorageCancellationProvenance(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	storageErr := m.store.BackgroundWrite(ctx, func(context.Context, *sql.Tx) error {
		t.Fatal("cancelled writer admitted")
		return nil
	})
	if !core.IsClassifiedStorageCancellation(storageErr) {
		t.Fatalf("direct classified error absent: %v", storageErr)
	}
	pure := fmt.Errorf("wrapped: %w", storageErr)
	mixed := fmt.Errorf("wrapped: %w", errors.Join(storageErr, invalid()))
	if core.IsClassifiedStorageCancellation(pure) || core.IsClassifiedStorageCancellation(mixed) {
		t.Fatal("exact classifier searched descendants")
	}
	if !retentionDeployCancellationOnly(pure) || retentionDeployCancellationOnly(mixed) {
		t.Fatal("wrapped mixed failure suppressed or pure stop rejected")
	}
}

func TestValidationReadCancellationProvenance(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		code  string
		cause error
	}{
		{"cancel", fmt.Errorf("read: %w", context.Canceled), "backup_unavailable", context.Canceled},
		{"deadline", context.DeadlineExceeded, "backup_unavailable", context.DeadlineExceeded},
		{"missing", sql.ErrNoRows, "backup_invalid", nil},
		{"mixed", fmt.Errorf("read: %w", errors.Join(context.Canceled, invalid())), "backup_invalid", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validationReadError(t.Context(), tc.err)
			backupCode(t, err, tc.code)
			if tc.cause != nil {
				if !errors.Is(err, tc.cause) {
					t.Fatalf("lost explicit context stop: %v", err)
				}
			} else if retentionDeployCancellationOnly(err) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("hard validation failure became interruption: %v", err)
			}
		})
	}
}

func TestManagedValidationRetainsPrivateFileReadFailure(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	if err := m.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	status, err := ReadStoreStatus(t.Context(), m.store)
	if err != nil || status.LastSuccess == nil {
		t.Fatal(status, err)
	}
	dir := status.LastSuccess.Path
	manifest, err := inspectBundleIntegrity(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, manifest.Database.Path)
	if err := os.Chmod(path, 0200); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0600)
	if f, err := os.Open(path); err == nil {
		f.Close()
		t.Skip("this account can read a write-only private file")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	_, err = inspectBundleIntegrity(t.Context(), dir)
	backupCode(t, err, "backup_unavailable")
}
