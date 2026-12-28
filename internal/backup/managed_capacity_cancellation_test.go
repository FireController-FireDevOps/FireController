package backup

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

// Interrupt the real SQL query at connection acquisition or immediately
// after it returns rows. No timing sleeps or successful fake reads.
type retainedBudgetStopContext struct {
	context.Context
	cancel context.CancelCauseFunc
	phase  string
	once   sync.Once
	fired  atomic.Bool
}

func (c *retainedBudgetStopContext) Done() <-chan struct{} {
	if c.Context.Err() == nil {
		var pcs [64]uintptr
		n := runtime.Callers(2, pcs[:])
		frames := runtime.CallersFrames(pcs[:n])
		for {
			frame, more := frames.Next()
			if frame.Function == c.phase {
				c.once.Do(func() {
					c.fired.Store(true)
					c.cancel(backupphase.ErrCancelledByDeploy)
				})
				break
			}
			if !more {
				break
			}
		}
	}
	return c.Context.Done()
}

func TestManagedRetainedBudgetPreservesDeployStop(t *testing.T) {
	_, m := newManagedFixture(t, 2)
	if reports := runManaged(t, m, 1); len(reports) != 0 {
		t.Fatal(reports)
	}
	if reached, err := m.retainedByteBudgetReached(t.Context()); err != nil || reached {
		t.Fatalf("fixture should have available budget: %v, %v", reached, err)
	}
	for _, tc := range []struct {
		name, phase string
		empty       bool
	}{
		{"query", "database/sql.(*DB).conn", false},
		{"rows", "database/sql.(*Rows).initContextClose", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			ctx := &retainedBudgetStopContext{Context: base, cancel: cancel, phase: tc.phase}
			if tc.empty {
				original := m.config.Destination
				m.config.Destination = t.TempDir()
				defer func() { m.config.Destination = original }()
			}

			reached, err := m.retainedByteBudgetReached(ctx)
			if !ctx.fired.Load() || reached || backupphase.RecordedStop(err) != backupphase.DeployStop {
				t.Fatalf("retained-budget %s did not preserve proven deploy stop: fired=%v reached=%v stop=%v err=%v", tc.name, ctx.fired.Load(), reached, backupphase.RecordedStop(err), err)
			}
			backupCode(t, err, "backup_unavailable")
			if reached, err := m.retainedByteBudgetReached(t.Context()); err != nil || reached {
				t.Fatalf("uncanceled retry failed: %v, %v", reached, err)
			}
		})
	}
}

func TestManagedRetainedBudgetIndependentReadFailure(t *testing.T) {
	f, m := newManagedFixture(t, 2)
	if _, err := f.store.DB().ExecContext(t.Context(), "DROP TABLE managed_backup_bundles"); err != nil {
		t.Fatal(err)
	}
	reached, err := m.retainedByteBudgetReached(t.Context())
	if reached || backupphase.RecordedStop(err) != backupphase.NoStop {
		t.Fatalf("independent storage failure became a stop: %v, %v", reached, err)
	}
	backupCode(t, err, "backup_unavailable")
}
