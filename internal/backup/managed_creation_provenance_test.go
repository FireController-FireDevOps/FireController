package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestManagedDeployBackgroundWriteFailureProvenance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result func(context.Context) error
		pure   bool
	}{
		{"pure", func(ctx context.Context) error { return ctx.Err() }, true},
		{"wrapped pure", func(ctx context.Context) error { return fmt.Errorf("stop: %w", ctx.Err()) }, true},
		{"hard", func(context.Context) error { return invalid() }, false},
		{"mixed", func(ctx context.Context) error { return errors.Join(ctx.Err(), invalid()) }, false},
		{"wrapped mixed", func(ctx context.Context) error { return fmt.Errorf("combined: %w", errors.Join(ctx.Err(), invalid())) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, m := newManagedFixture(t, 1)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			err := m.store.BackgroundWrite(ctx, func(ctx context.Context, _ *sql.Tx) error {
				cancel(backupphase.ErrCancelledByDeploy)
				return tc.result(ctx)
			})
			if err == nil || retentionDeployCancellationOnly(err) != tc.pure {
				t.Fatalf("background write lost failure provenance: pure=%t err=%v", tc.pure, err)
			}
		})
	}
}

func TestManagedBackgroundWritePreservesSQLFailureDuringDeploy(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	err := m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, writeErr := tx.ExecContext(ctx, "INSERT INTO synthetic_missing_backup_table VALUES(1)")
		if writeErr == nil {
			t.Fatal("synthetic write unexpectedly succeeded")
		}
		cancel(backupphase.ErrCancelledByDeploy)
		return writeErr
	})
	if err == nil || retentionDeployCancellationOnly(err) {
		t.Fatalf("SQL write failure misclassified as deploy cancellation: %v", err)
	}
	backupCode(t, err, "storage_unavailable")
}

func TestManagedDeployCreationFailureProvenance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result func(context.Context) error
		pure   bool
	}{
		{"pure", func(ctx context.Context) error { return ctx.Err() }, true},
		{"wrapped pure", func(ctx context.Context) error { return fmt.Errorf("stop: %w", ctx.Err()) }, true},
		{"hard invalid", func(context.Context) error { return invalid() }, false},
		{"hard unavailable", func(context.Context) error { return unavailable() }, false},
		{"mixed", func(ctx context.Context) error { return errors.Join(ctx.Err(), invalid()) }, false},
		{"actual cancelled preflight", func(ctx context.Context) error { return checkContext(ctx) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			m.create = func(ctx context.Context, store *core.Store, source, destination string) (createdBundle, error) {
				cancel(backupphase.ErrCancelledByDeploy)
				if tc.name == "actual cancelled preflight" {
					return createManaged(ctx, store, source, destination)
				}
				return createdBundle{}, tc.result(ctx)
			}
			err = m.attempt(ctx)
			got, readErr := ReadStoreStatus(t.Context(), m.store)
			if readErr != nil || got.LastAttempt == nil || got.LastSuccess == nil || *got.LastSuccess != *before.LastSuccess {
				t.Fatal(got, readErr)
			}
			if tc.pure {
				if !errors.Is(err, errDeployCancelled) || got.LastAttempt.State != backupphase.CancelledByDeploy || got.LastAttempt.Reason != "" {
					t.Fatalf("pure deploy rejected: %+v %v", got.LastAttempt, err)
				}
			} else if err == nil || errors.Is(err, errDeployCancelled) || got.LastAttempt.State != "failed" || got.LastAttempt.Reason == "" {
				t.Fatalf("independent creation failure suppressed: %+v %v", got.LastAttempt, err)
			}
		})
	}
}

func TestManagedRetentionWriteFailureSurvivesDeployCancellation(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	if err := m.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	_, err := m.maintainWithRetention(ctx, m.config.Timeout, false, func(ctx context.Context, _ *managedRetentionOutcome) error {
		return m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			_, writeErr := tx.ExecContext(ctx, "INSERT INTO synthetic_missing_backup_table VALUES(1)")
			if writeErr == nil {
				t.Fatal("synthetic write unexpectedly succeeded")
			}
			cancel(backupphase.ErrCancelledByDeploy)
			return writeErr
		})
	})
	status, readErr := ReadStoreStatus(t.Context(), m.store)
	if readErr != nil || status.Retention == nil || status.Retention.State != "failed" || status.Retention.Reason != "backup_retention_failed" || errors.Is(err, errDeployCancelled) {
		t.Fatal(status, err, readErr)
	}
	backupCode(t, err, "backup_retention_failed")
}
