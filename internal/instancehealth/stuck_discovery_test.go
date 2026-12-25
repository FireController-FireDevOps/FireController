package instancehealth_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestStuckDiscoveryDoesNotStarveLaterOperation(t *testing.T) {
	checkStuckDiscoveryAndRecovery(t, 51, 0)
}

func TestStuckRecoveryRotatesPastPersistentFirstPage(t *testing.T) {
	checkStuckDiscoveryAndRecovery(t, 251, 1)
}

func checkStuckDiscoveryAndRecovery(t *testing.T, total, additionalRecoveryTicks int) {
	t.Helper()
	f := setup(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	operation := func(n int) string { return fmt.Sprintf("operation_%03d", n) }
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_execution_config
 (project_id,revision,body_json) VALUES(?,1,'{}')`, f.home); err != nil {
			return err
		}
		// Seed the entire roster in this one transaction without reparsing
		// the same three inserts for every operation.
		insertOperation, err := tx.PrepareContext(ctx, `INSERT INTO review_operations
 (id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at)
 VALUES(?,?,?,?,1,?, 'cli',?, 'active',1,'',?,?,?)`)
		if err != nil {
			return err
		}
		defer insertOperation.Close()
		insertAttempt, err := tx.PrepareContext(ctx, `INSERT INTO review_execution_attempts
 (id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id)
 VALUES(?,?,?,'fixture','normal','active',1,'{}','','')`)
		if err != nil {
			return err
		}
		defer insertAttempt.Close()
		insertTransition, err := tx.PrepareContext(ctx, `INSERT INTO review_execution_transitions
 (attempt_id,revision,state,reason,external_id,created_at) VALUES(?,1,'active','','',?)`)
		if err != nil {
			return err
		}
		defer insertTransition.Close()
		head := strings.Repeat("a", 40)
		for i := 1; i <= total; i++ {
			at := core.ReceiptTimestamp(now.Add(-3*time.Hour + time.Duration(i)*time.Second))
			id, attempt := operation(i), fmt.Sprintf("attempt_%03d", i)
			if _, err := insertOperation.ExecContext(ctx, id, f.home, f.operator, f.operator, i, head, attempt, at, at); err != nil {
				return err
			}
			if _, err := insertAttempt.ExecContext(ctx, attempt, id, f.home); err != nil {
				return err
			}
			if _, err := insertTransition.ExecContext(ctx, attempt, at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed stuck-operation fixture: %v", err)
	}
	m := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time { return now }, DataDir: f.dir})
	countOpen := func(want int) {
		t.Helper()
		var got int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues
 WHERE kind='stuck_review_operation' AND state='open'`).Scan(&got); err != nil || got != want {
			t.Fatalf("open stuck issues = %d, want %d (err %v)", got, want, err)
		}
	}
	tickNumber := 0
	tick := func() {
		t.Helper()
		tickNumber++
		if err := m.Check(t.Context()); err != nil {
			t.Fatalf("stuck-operation monitor tick %d: %v", tickNumber, err)
		}
		now = now.Add(instancehealth.Tick)
	}
	for seen := 50; seen < total; seen += 50 {
		tick()
		countOpen(seen)
	}
	tick()
	countOpen(total) // The tracked row displaced by discovery must also stay open.
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE review_operations SET state='completed',revision=2,updated_at=? WHERE id=?`,
			core.ReceiptTimestamp(now), operation(total-1))
		return err
	}); err != nil {
		t.Fatalf("mark fixture operation completed: %v", err)
	}
	for range additionalRecoveryTicks {
		tick()
		countOpen(total)
	}
	tick()
	countOpen(total - 1)
	var state string
	if err := f.store.DB().QueryRow(`SELECT state FROM instance_health_issues
 WHERE kind='stuck_review_operation' AND subject=?`, operation(total-1)).Scan(&state); err != nil || state != "resolved" {
		t.Fatalf("recovered issue state=%q, err=%v", state, err)
	}
}
