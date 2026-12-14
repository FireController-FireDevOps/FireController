package historycollect

import (
	"context"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

func TestCollectionQuietWaitSurvivesReadAdmission(t *testing.T) {
	t.Run("retry-before-deadline", func(t *testing.T) { testCollectionWaitAdmission(t, 5*time.Second, false) })
	t.Run("one-final-read-after-deadline", func(t *testing.T) { testCollectionWaitAdmission(t, time.Minute, true) })
}

func testCollectionWaitAdmission(t *testing.T, duration time.Duration, wantFinal bool) {
	t.Helper()
	f := newCollectionStoreFixture(t)
	project, worker := f.project(t, "selected/repository")
	scope := f.scope(t, project, worker, f.admin)
	e := f.engine(t)
	receipt := f.enqueue(t, scope, "read-admission", Selection{[]int64{47}})
	before := collectionStoreRows(t, f)
	f.store.DB().SetMaxOpenConns(1)
	conn, err := f.store.DB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	beforeWait := f.store.DB().Stats().WaitCount
	finalRead := make(chan bool, 1)
	recovered := make(chan struct{}, 1)
	done := make(chan collectionWaitResult, 1)
	observation := make(chan context.CancelFunc, 1)
	clock := waitObservationClock{now: time.Now, withDeadline: func(ctx context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
		budget, expire := context.WithDeadline(ctx, deadline)
		observation <- expire
		return budget, expire
	}}
	go func() {
		budgetedReadQueued := false
		value, expired, err := e.waitWithReadAdmission(ctx, scope, receipt.ID, duration, func(ctx context.Context, deadline time.Time, read func(context.Context) error) error {
			if deadline.IsZero() {
				finalRead <- budgetedReadQueued
			} else if actual, ok := ctx.Deadline(); !ok || !actual.Equal(deadline) {
				t.Errorf("observation read context deadline = %v, want %v", actual, deadline)
			}
			attempts := 0
			err := core.RetryReadAdmission(ctx, deadline, func(ctx context.Context) error {
				attempts++
				return read(ctx)
			})
			if !deadline.IsZero() && err != nil && attempts > 0 &&
				f.store.DB().Stats().WaitCount > beforeWait {
				budgetedReadQueued = true
			}
			if err == nil && !deadline.IsZero() && attempts > 1 {
				recovered <- struct{}{}
			}
			return err
		}, clock)
		if err == nil && expired != wantFinal {
			t.Errorf("observation expired = %t, want %t", expired, wantFinal)
		}
		done <- collectionWaitResult{value, err}
	}()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(4 * time.Second)
	defer timeout.Stop()
	if wantFinal {
		var expire context.CancelFunc
		select {
		case expire = <-observation:
		case <-timeout.C:
			t.Fatal("wait never set its observation deadline")
		}
		for f.store.DB().Stats().WaitCount <= beforeWait {
			select {
			case got := <-done:
				t.Fatalf("wait ended before read admission: %v", got.err)
			case <-timeout.C:
				t.Fatal("budgeted read never reached the held pool")
			case <-tick.C:
			}
		}
		expire()
		// Keep the pool held until Wait itself selects the unbudgeted
		// final-read branch, not merely until another attempt starts.
		select {
		case budgetedReadQueued := <-finalRead:
			if !budgetedReadQueued {
				t.Fatal("wait selected its final read before a budgeted read queued and returned")
			}
		case got := <-done:
			t.Fatalf("wait ended without a final read: %v", got.err)
		case <-timeout.C:
			t.Fatal("wait never selected the final read")
		}
	} else {
		for f.store.DB().Stats().WaitCount < beforeWait+2 {
			select {
			case got := <-done:
				t.Fatalf("wait ended before its admission retry: %v", got.err)
			case <-timeout.C:
				t.Fatal("wait never made a second read admission attempt")
			case <-tick.C:
			}
		}
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	if !wantFinal {
		// A successful queued read keeps Wait subscribed. Observe the real
		// retry returning successfully, then detach the caller normally.
		select {
		case <-recovered:
		case got := <-done:
			t.Fatalf("wait ended before its retry succeeded: %v", got.err)
		case <-time.After(2 * time.Second):
			t.Fatal("retry did not recover the queued operation")
		}
		cancel()
	}
	select {
	case got := <-done:
		if wantFinal {
			if got.err != nil || got.operation.State != "queued" || got.operation.ID != receipt.ID {
				t.Fatal("wrong recovered result", got.err)
			}
		} else {
			collectionStoreCode(t, got.err, "overloaded")
			if got.operation.ID != "" {
				t.Fatal("detached caller received an operation")
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("recovered wait did not return")
	}
	select {
	case <-finalRead:
		t.Fatal("wait made an unexpected additional final read")
	default:
	}
	collectionWaitCount(t, e, 0)
	if collectionStoreRows(t, f) != before || len(f.provider.calls) != 0 {
		t.Fatal("read retry mutated state or contacted provider")
	}
}

func TestCollectionTerminalReadFinishingAfterObservationUsesFreshRead(t *testing.T) {
	f := newCollectionStoreFixture(t)
	project, worker := f.project(t, "selected/repository")
	scope := f.scope(t, project, worker, f.admin)
	e := f.engine(t)
	receipt := f.enqueue(t, scope, "ordinary-terminal", Selection{[]int64{47}})
	if _, err := e.Change(t.Context(), scope, receipt.ID, "cancel-ordinary-terminal", "cancel", receipt.Revision); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	clock := waitObservationClock{now: func() time.Time { return now }, withDeadline: context.WithDeadline}
	var reads []bool
	got, expired, err := e.waitWithReadAdmission(t.Context(), scope, receipt.ID, time.Minute,
		func(ctx context.Context, deadline time.Time, read func(context.Context) error) error {
			reads = append(reads, deadline.IsZero())
			if !deadline.IsZero() {
				// Simulate an authorized read completing after the logical
				// deadline while the observation timer has not fired yet.
				now = deadline.Add(time.Nanosecond)
			}
			return read(ctx)
		}, clock)
	if err != nil || !expired || got.ID != receipt.ID || got.State != "canceled" ||
		len(reads) != 2 || reads[0] || !reads[1] {
		t.Fatalf("late terminal read bypassed the fresh authorized read: %+v expired=%t reads=%v err=%v", got, expired, reads, err)
	}
	collectionWaitCount(t, e, 0)
}
