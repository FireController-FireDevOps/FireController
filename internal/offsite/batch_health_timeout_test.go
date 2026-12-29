package offsite

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestBatchHealthBoundsDetachedFilesystemWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slots := make(healthIO, 1)
		parent, cancel := context.WithCancel(t.Context())
		cancel()
		release := make(chan struct{})
		err := slots.run(parent, time.Second, func(ctx context.Context) error {
			if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
				t.Error("missing independent report budget")
			}
			<-release
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Error("worker deadline did not expire")
			}
			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("wait returned %v", err)
		}
		if err := slots.run(parent, time.Second, func(context.Context) error { t.Error("admitted second worker"); return nil }); err == nil {
			t.Error("missing overload error")
		}
		close(release)
		synctest.Wait()
		if err := slots.run(parent, time.Second, func(ctx context.Context) error { return ctx.Err() }); err != nil {
			t.Fatal("slot not recovered", err)
		}
	})
}

func TestBatchHealthStalledOutputKeepsReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		err := writeBatchHealth(t.Context(), "a", func(context.Context) error {
			<-release
			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		write := func(ctx context.Context) error { return ctx.Err() }
		if err := writeBatchHealth(t.Context(), "a", write); err == nil {
			t.Error("overlapping report allowed")
		}
		if err := writeBatchHealth(t.Context(), "b", write); err != nil {
			t.Error("other report blocked", err)
		}
		close(release)
		synctest.Wait()
		if err := writeBatchHealth(t.Context(), "a", write); err != nil {
			t.Error("reservation not released", err)
		}
	})
}
