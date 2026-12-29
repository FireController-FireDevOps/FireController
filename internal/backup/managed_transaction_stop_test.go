package backup

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	sqlite3 "modernc.org/sqlite/lib"
)

// Model the grabConn race deterministically: its first Done check has already
// passed, but the transaction context has stopped and automatic rollback has
// won before tx.isDone is examined. Only the Done check is bypassed here;
// Err and Cause still describe the original transaction's actual cancellation.
type afterTransactionDoneCheck struct{ context.Context }

func (afterTransactionDoneCheck) Done() <-chan struct{} { return nil }

func TestManagedOwnedTransactionRollbackStop(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	for _, tc := range []struct {
		name string
		stop backupphase.Stop
	}{
		{"deploy", backupphase.DeployStop},
		{"caller", backupphase.CallerStop},
		{"timeout", backupphase.TimeoutStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ctx context.Context
			var cancel context.CancelFunc
			var trigger func()
			switch tc.stop {
			case backupphase.DeployStop:
				c, stop := context.WithCancelCause(t.Context())
				ctx = c
				cancel = func() { stop(nil) }
				trigger = func() { stop(backupphase.ErrCancelledByDeploy) }
			case backupphase.CallerStop:
				ctx, cancel = context.WithCancel(t.Context())
				trigger = cancel
			case backupphase.TimeoutStop:
				ctx, cancel = context.WithTimeout(t.Context(), 250*time.Millisecond)
				trigger = func() { <-ctx.Done() }
			}
			defer cancel()
			tx, err := m.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			trigger()
			// Wait for database/sql's own rollback, not an explicit test Rollback.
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
			observed := afterTransactionDoneCheck{ctx}
			_, err = m.pendingRetention(observed, tx)
			if managedStop(ctx, err) != tc.stop {
				t.Fatalf("pending retained stop=%v want=%v err=%v", managedStop(ctx, err), tc.stop, err)
			}
			_, err = loadManaged(observed, tx)
			if managedStop(ctx, err) != tc.stop {
				t.Fatalf("load retained stop=%v want=%v err=%v", managedStop(ctx, err), tc.stop, err)
			}
			for _, readCtx := range []context.Context{ctx, observed} {
				_, err = validateSchemaMode(readCtx, tx, false, false, false)
				backupCode(t, err, "backup_unavailable")
				if managedStop(ctx, err) != tc.stop {
					t.Errorf("owned schema read stop=%v want=%v err=%v", managedStop(ctx, err), tc.stop, err)
				}
			}
			for _, hard := range []error{sql.ErrNoRows, coordinationReadFailure(sqlite3.SQLITE_FULL), coordinationReadFailure(sqlite3.SQLITE_CORRUPT), errors.Join(sql.ErrTxDone, sql.ErrNoRows), errors.Join(context.Canceled, sql.ErrNoRows)} {
				failure := classifySchemaInventoryRead(ctx, hard)
				if got := ownedSchemaReadError(ctx, tx, failure); got != failure || managedStop(ctx, got) != backupphase.NoStop || !errors.Is(got, hard) {
					t.Fatal("independent schema read acquired stop provenance", got)
				}
			}
			failure := classifySchemaInventoryRead(ctx, sql.ErrTxDone)
			if got := ownedSchemaReadError(ctx, m.store.DB(), failure); got != failure || managedStop(ctx, got) != backupphase.NoStop {
				t.Fatal("non-owned schema read acquired rollback provenance", got)
			}
			for _, validate := range []func(context.Context, sqlReader) error{validateProjectUpsertKeys, validateReviewOrderRows} {
				err = validate(observed, tx)
				backupCode(t, err, "backup_unavailable")
				if managedStop(ctx, err) != tc.stop {
					t.Errorf("owned follow-on schema/review-order read stop=%v want=%v err=%v", managedStop(ctx, err), tc.stop, err)
				}
			}
			err = validateInstalledRetainedReviewProjections(observed, tx, false)
			if managedStop(ctx, err) != tc.stop {
				t.Fatalf("retained review projection stop=%v want=%v err=%v", managedStop(ctx, err), tc.stop, err)
			}
			raw := reviews.ValidateHistoryReferences(observed, tx)
			if raw != sql.ErrTxDone {
				t.Fatal("expected exact raw rollback sentinel", raw)
			}
			if err = retainedReviewTransactionError(observed, tx, raw); managedStop(ctx, err) != tc.stop {
				t.Fatalf("snapshot history stop=%v want=%v err=%v", managedStop(ctx, err), tc.stop, err)
			}
			for _, hard := range []error{sql.ErrTxDone, errors.Join(sql.ErrTxDone, sql.ErrNoRows), sql.ErrNoRows} {
				if managedStop(ctx, retentionReadError(ctx, hard)) != backupphase.NoStop || managedStop(ctx, managedTransactionReadError(ctx, m.store.DB(), hard)) != backupphase.NoStop || managedStop(ctx, retainedReviewTransactionError(ctx, m.store.DB(), hard)) != backupphase.NoStop || managedStop(ctx, validatedSchemaTransactionError(ctx, m.store.DB(), hard)) != backupphase.NoStop {
					t.Fatal("generic read incorrectly acquired owned rollback provenance", hard)
				}
			}
			for _, hard := range []error{errors.Join(sql.ErrTxDone, sql.ErrNoRows), sql.ErrNoRows} {
				if managedStop(ctx, managedTransactionReadError(ctx, tx, hard)) != backupphase.NoStop || managedStop(ctx, retainedReviewTransactionError(ctx, tx, hard)) != backupphase.NoStop || managedStop(ctx, validatedSchemaTransactionError(ctx, tx, hard)) != backupphase.NoStop {
					t.Fatal("independent transaction failure became a stop", hard)
				}
			}
		})
	}
	// An already closed transaction with a live context is not cancellation.
	tx, err := m.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	_, err = validateSchemaMode(t.Context(), tx, false, false, false)
	backupCode(t, err, "backup_unavailable")
	if managedStop(t.Context(), err) != backupphase.NoStop {
		t.Fatal("independently closed schema transaction became a stop", err)
	}
	if err = retainedReviewTransactionError(t.Context(), tx, sql.ErrTxDone); managedStop(t.Context(), err) != backupphase.NoStop {
		t.Fatal("independently closed history transaction became a stop", err)
	}
	_, err = m.pendingRetention(t.Context(), tx)
	if managedStop(t.Context(), err) != backupphase.NoStop {
		t.Fatal("independently closed transaction became a stop", err)
	}
}
