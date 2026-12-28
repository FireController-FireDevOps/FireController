package backup

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestSnapshotMetadataAutomaticRollbackPreservesStop(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	tx, err := m.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	cancel(backupphase.ErrCancelledByDeploy)
	// Wait for database/sql's own rollback, rather than explicitly ending
	// the transaction. Model only the grabConn Done-check race.
	bound := time.Now().Add(3 * time.Second)
	for {
		var n int
		raw := tx.QueryRowContext(context.WithoutCancel(ctx), "SELECT 1").Scan(&n)
		if raw == sql.ErrTxDone {
			break
		}
		if time.Now().After(bound) {
			t.Fatal("automatic rollback did not win", raw)
		}
		runtime.Gosched()
	}
	err = validateSnapshotIdentity(afterTransactionDoneCheck{ctx}, tx, Manifest{})
	backupCode(t, err, "backup_unavailable")
	if managedStop(ctx, err) != backupphase.DeployStop {
		t.Fatal("owned snapshot rollback lost deploy stop", err)
	}
	for _, hard := range []error{sql.ErrNoRows, errors.Join(sql.ErrTxDone, sql.ErrNoRows), errors.Join(context.Canceled, sql.ErrNoRows)} {
		err := snapshotReadError(ctx, tx, hard, invalid())
		backupCode(t, err, "backup_invalid")
		if managedStop(ctx, err) != backupphase.NoStop {
			t.Fatalf("independent or mixed snapshot read became deploy interruption: %v", hard)
		}
	}
	// An explicitly closed transaction with a live context remains invalid.
	other, err := m.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Rollback(); err != nil {
		t.Fatal(err)
	}
	err = validateSnapshotIdentity(t.Context(), other, Manifest{})
	backupCode(t, err, "backup_invalid")
	if managedStop(t.Context(), err) != backupphase.NoStop {
		t.Fatal("explicit transaction closure became a stop", err)
	}
}

type independentSchemaRead struct {
	sqlReader
	cancel context.CancelCauseFunc
}

func (r independentSchemaRead) QueryRowContext(ctx context.Context, _ string, _ ...any) *sql.Row {
	// QueryRow retains an actual SQLite query failure, then a deploy arrives
	// before Scan surfaces it to the inventory boundary.
	row := r.sqlReader.QueryRowContext(context.WithoutCancel(ctx), "SELECT nonexistent_column FROM sqlite_schema")
	r.cancel(backupphase.ErrCancelledByDeploy)
	return row
}

func TestValidatedSchemaIndependentFailureSurvivesDeploy(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	err := validatePublicSiteIdentity(ctx, independentSchemaRead{m.store.DB(), cancel})
	backupCode(t, err, "backup_unavailable")
	if managedStop(ctx, err) != backupphase.NoStop {
		t.Fatal("independent schema SQL read became deploy stop", err)
	}
	for _, tc := range []struct {
		name  string
		cause error
		code  string
		stop  backupphase.Stop
	}{
		{"mismatch", core.Fail("schema_invalid", "Synthetic invalid schema.", 500), "backup_invalid", backupphase.NoStop},
		{"mixed", errors.Join(context.Canceled, sql.ErrNoRows), "backup_invalid", backupphase.NoStop},
		{"cancel", context.Canceled, "backup_unavailable", backupphase.DeployStop},
		{"deadline", context.DeadlineExceeded, "backup_unavailable", backupphase.TimeoutStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := snapshotReadError(ctx, nil, tc.cause, invalid())
			backupCode(t, got, tc.code)
			if managedStop(ctx, got) != tc.stop {
				t.Fatal("wrong schema stop", managedStop(ctx, got), tc.stop, got)
			}
		})
	}
}

func TestManagedCreationRemainingValidatorsPreserveDeployStop(t *testing.T) {
	for _, phase := range []string{
		"backup.validateCLIEvidenceRecovery",
		"backup.validateProjectHandleRows",
		"backup.validateJobSummaryRows",
		"reviewexec.ValidateAllowanceSnapshot",
		"reviewexec.ValidateOperationWaitsSnapshot",
		"reviewexec.ValidateRoundSnapshot",
	} {
		t.Run(phase, func(t *testing.T) {
			_, m := newManagedFixture(t, 1)
			if err := m.attempt(t.Context()); err != nil {
				t.Fatal(err)
			}
			before, err := ReadStoreStatus(t.Context(), m.store)
			if err != nil || before.LastSuccess == nil {
				t.Fatal(before, err)
			}
			parent, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			var selected *historyScanCancellation
			m.create = func(ctx context.Context, store *core.Store, source, destination string) (createdBundle, error) {
				selected = &historyScanCancellation{Context: ctx, cancel: func() { cancel(backupphase.ErrCancelledByDeploy) }, phase: "github.com/FireController-FireDevOps/FireController/internal/" + phase}
				return createManaged(selected, store, core.NewID("backup"), source, destination, nil)
			}
			err = m.attempt(parent)
			if selected == nil || !selected.fired.Load() {
				t.Fatal("actual creation did not reach selected validator", err)
			}
			got, readErr := ReadStoreStatus(t.Context(), m.store)
			if readErr != nil || got.LastAttempt == nil || got.LastSuccess == nil || *got.LastSuccess != *before.LastSuccess {
				t.Fatal(got, readErr)
			}
			if !errors.Is(err, errDeployCancelled) || got.LastAttempt.State != backupphase.CancelledByDeploy || got.LastAttempt.Reason != "" {
				t.Fatalf("validator stop lost its provenance: %+v %v", got.LastAttempt, err)
			}
		})
	}
}

// Stop after the first review-order read has completed. Only the second
// grabConn Done check is modeled as already passed, and the actual transaction
// must have automatically rolled back before the query resumes.
type secondReviewOrderReadStop struct {
	context.Context
	t      *testing.T
	tx     *sql.Tx
	cancel context.CancelCauseFunc
	reads  int
}

func (c *secondReviewOrderReadStop) Done() <-chan struct{} {
	var pcs [16]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		frame, more := frames.Next()
		if frame.Function == "database/sql.(*Tx).grabConn" {
			c.reads++
			if c.reads == 2 {
				c.cancel(backupphase.ErrCancelledByDeploy)
				bound := time.Now().Add(3 * time.Second)
				for {
					var n int
					raw := c.tx.QueryRowContext(context.WithoutCancel(c.Context), "SELECT 1").Scan(&n)
					if raw == sql.ErrTxDone {
						return nil
					}
					if time.Now().After(bound) {
						c.t.Fatal("automatic rollback did not win", raw)
					}
					runtime.Gosched()
				}
			}
			break
		}
		if !more {
			break
		}
	}
	return c.Context.Done()
}

func TestSecondReviewOrderReadAutomaticRollbackPreservesStop(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	tx, err := m.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	read := &secondReviewOrderReadStop{Context: ctx, t: t, tx: tx, cancel: cancel}
	err = validateReviewOrderRows(read, tx)
	backupCode(t, err, "backup_unavailable")
	if read.reads != 2 || managedStop(ctx, err) != backupphase.DeployStop {
		t.Fatalf("second review-order read lost deploy stop: reads=%d, err=%v", read.reads, err)
	}
}
