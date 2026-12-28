package backup

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestManagedStatusScanAfterNextPreservesDeployStop(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	rows, err := m.store.DB().QueryContext(ctx, "SELECT singleton,body_json FROM managed_backup_state")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("missing fixture singleton", rows.Err())
	}
	cancel(backupphase.ErrCancelledByDeploy)
	// Observe the actual database/sql close after Next without relying on a
	// timer or predicting goroutine dispatch. Scan may read the same row
	// repeatedly until the cancellation goroutine closes it.
	bound := time.Now().Add(3 * time.Second)
	for {
		var id int
		var body sql.NullString
		raw := rows.Scan(&id, &body)
		if errors.Is(raw, context.Canceled) {
			break
		}
		if raw != nil || time.Now().After(bound) {
			t.Fatal("rows did not return cancellation after Next", raw)
		}
		runtime.Gosched()
	}
	_, err = scanManagedStatusRow(ctx, rows)
	backupCode(t, err, "backup_unavailable")
	if managedStop(ctx, err) != backupphase.DeployStop {
		t.Fatal("real managed row scan lost deploy cancellation", err)
	}
}

func TestManagedStatusScanRejectsIndependentInvalidContent(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	for _, query := range []string{"SELECT 'not an integer','private text'", "SELECT 2,'private text'", "SELECT 1,NULL"} {
		rows, err := m.store.DB().QueryContext(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		if !rows.Next() {
			rows.Close()
			t.Fatal("missing synthetic row")
		}
		// The row belongs to a live query, so a concurrent cancelled
		// validation context cannot turn a scan/content defect into a stop.
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(backupphase.ErrCancelledByDeploy)
		_, err = scanManagedStatusRow(ctx, rows)
		rows.Close()
		backupCode(t, err, "backup_invalid")
		if managedStop(ctx, err) != backupphase.NoStop {
			t.Fatal("independent invalid scan/content became deploy stop", err)
		}
	}
}
