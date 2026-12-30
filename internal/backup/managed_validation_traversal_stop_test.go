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
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	sqlite3 "modernc.org/sqlite/lib"
)

// Cancel on the real directory traversal of the deletion candidate, not
// during the earlier keeper inspection or an injected verification result.
type candidateTraversalStop struct {
	context.Context
	cancel context.CancelCauseFunc
	fired  atomic.Bool
}

func (c *candidateTraversalStop) Err() error {
	if c.Context.Err() == nil {
		var pcs [40]uintptr
		n := runtime.Callers(2, pcs[:])
		frames := runtime.CallersFrames(pcs[:n])
		traversal, candidate := false, false
		for {
			frame, more := frames.Next()
			traversal = traversal || strings.HasSuffix(frame.Function, "/backup.checkBundleFiles")
			candidate = candidate || strings.HasSuffix(frame.Function, "/backup.(*Manager).verifyOwnedBundle")
			if !more {
				break
			}
		}
		if traversal && candidate {
			c.fired.Store(true)
			c.cancel(backupphase.ErrCancelledByDeploy)
		}
	}
	return c.Context.Err()
}

func TestManagedRetentionCandidateTraversalDeployStopCanRetry(t *testing.T) {
	m, b, before := retentionCancellationFixture(t)
	path := filepath.Join(b.destination, b.id)
	base, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	ctx := &candidateTraversalStop{Context: base, cancel: cancel}
	err := m.retain(ctx)
	if !ctx.fired.Load() || context.Cause(base) != backupphase.ErrCancelledByDeploy {
		t.Fatal("real candidate traversal was not interrupted", err)
	}
	if state := retentionBundleState(t, m, b); state != "retained" || !errors.Is(err, errManagedVerificationInterrupted) ||
		managedStop(ctx, err) != backupphase.DeployStop {
		t.Fatalf("untouched candidate became %s, err=%v", state, err)
	}
	if !reflect.DeepEqual(before, restoreTree(t, path)) {
		t.Fatal("cancelled candidate verification changed bundle bytes")
	}
	if err := m.retain(t.Context()); err != nil || retentionBundleState(t, m, b) != "deleted" {
		t.Fatal("fresh verification could not retry", err)
	}
}

func TestManagedTraversalIndependentLayoutFailureWins(t *testing.T) {
	dir := t.TempDir()
	for i := range 7 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	err := checkBundleFiles(ctx, dir, nil)
	backupCode(t, err, "backup_invalid")
	if managedStop(ctx, err) != backupphase.NoStop {
		t.Fatal("independent excessive directory inventory became a deploy stop")
	}
}

func TestManagedValidationArtifactReferenceDeployStop(t *testing.T) {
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
	installDiagnosticHandler(t, slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == "phase" && a.Value.String() == string(validationArtifactReferences) {
			cancel(backupphase.ErrCancelledByDeploy)
		}
		return a
	}}))
	err = m.attempt(ctx)
	if context.Cause(ctx) != backupphase.ErrCancelledByDeploy {
		t.Fatal("artifact reference boundary not reached")
	}
	got, readErr := ReadStoreStatus(t.Context(), m.store)
	if readErr != nil || got.LastAttempt == nil || got.LastSuccess == nil || *got.LastSuccess != *before.LastSuccess {
		t.Fatal(got, readErr)
	}
	if !errors.Is(err, errDeployCancelled) || got.LastAttempt.State != backupphase.CancelledByDeploy || got.LastAttempt.Reason != "" {
		t.Fatalf("actual validation stop not retryable: %+v %v", got.LastAttempt, err)
	}
}

func TestManagedValidationReviewHistoryDeployStop(t *testing.T) {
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
	installDiagnosticHandler(t, slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == "phase" && a.Value.String() == string(validationReviewHistory) {
			cancel(backupphase.ErrCancelledByDeploy)
		}
		return a
	}}))
	err = m.attempt(ctx)
	if context.Cause(ctx) != backupphase.ErrCancelledByDeploy {
		t.Fatal("review history boundary not reached")
	}
	got, readErr := ReadStoreStatus(t.Context(), m.store)
	if readErr != nil || got.LastAttempt == nil || got.LastSuccess == nil || *got.LastSuccess != *before.LastSuccess {
		t.Fatal(got, readErr)
	}
	if !errors.Is(err, errDeployCancelled) || got.LastAttempt.State != backupphase.CancelledByDeploy || got.LastAttempt.Reason != "" {
		t.Fatalf("actual validation stop not retryable: %+v %v", got.LastAttempt, err)
	}
}

func TestManagedRetainedReviewReadStopProvenance(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	for _, tc := range []struct {
		name  string
		cause error
		code  string
		stop  backupphase.Stop
	}{
		{"cancel", fmt.Errorf("read: %w", context.Canceled), "backup_unavailable", backupphase.DeployStop},
		{"missing", sql.ErrNoRows, "backup_invalid", backupphase.NoStop},
		{"mixed", errors.Join(context.Canceled, invalid()), "backup_invalid", backupphase.NoStop},
		{"corrupt", coordinationReadFailure(sqlite3.SQLITE_CORRUPT), "backup_invalid", backupphase.NoStop},
		{"operational", coordinationReadFailure(sqlite3.SQLITE_IOERR_READ), "backup_unavailable", backupphase.NoStop},
		{"full", coordinationReadFailure(sqlite3.SQLITE_FULL), "backup_unavailable", backupphase.NoStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := retainedReviewTransactionError(ctx, nil, tc.cause)
			backupCode(t, err, tc.code)
			if got := managedStop(ctx, err); got != tc.stop {
				t.Fatalf("read provenance %v, want %v", got, tc.stop)
			}
			if tc.name == "full" && (!errors.Is(err, tc.cause) || !strings.Contains(err.Error(), "ran out of writable storage")) {
				t.Fatal("independent full storage diagnostic lost")
			}
		})
	}
	// Actual cancelled SQL release lookup, not merely a wrapped sentinel.
	db := newRestoreFixture(t).store.DB()
	rc := captureReleases{ctx: ctx, db: db, cliTable: true, hostedTable: true}
	attempt := "review_attempt_" + strings.Repeat("a", 32)
	hash := strings.Repeat("b", 64)
	for _, hosted := range []bool{false, true} {
		err := validateCaptureReference(ctx, nil, attempt, "review_capture_"+hash[:32], hash, 1, hosted, func() (bool, error) {
			if hosted {
				return rc.hosted(attempt, hash)
			}
			return rc.cli(attempt)
		})
		backupCode(t, err, "backup_unavailable")
		if managedStop(ctx, err) != backupphase.DeployStop {
			t.Fatal("cancelled SQL release lookup lost provenance", err)
		}
	}
	for _, check := range []func(context.Context, sqlReader, map[string]Artifact, captureReleases) error{validateEvidenceReferences, validateObservationReferences} {
		err := check(ctx, db, nil, rc)
		backupCode(t, err, "backup_unavailable")
		if managedStop(ctx, err) != backupphase.DeployStop {
			t.Fatal("cancelled reference guard lost provenance", err)
		}
	}
}

type coordinationReadFailure int

func (e coordinationReadFailure) Code() int     { return int(e) }
func (e coordinationReadFailure) Error() string { return "synthetic SQLite read error" }
