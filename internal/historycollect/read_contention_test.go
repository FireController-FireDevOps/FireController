package historycollect

import (
	"context"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"sync/atomic"
	"testing"
	"time"
)

func TestCollectionQuietWaitSurvivesReadAdmission(t *testing.T) {
	t.Run("retry-before-deadline", func(t *testing.T) { testCollectionWaitAdmission(t, 3*time.Second) })
	t.Run("one-final-read-after-deadline", func(t *testing.T) { testCollectionWaitAdmission(t, 2050*time.Millisecond) })
}

func testCollectionWaitAdmission(t *testing.T, duration time.Duration) {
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
	done := make(chan collectionWaitResult, 1)
	go func() {
		value, err := e.Wait(ctx, scope, receipt.ID, duration)
		done <- collectionWaitResult{value, err}
	}()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for f.store.DB().Stats().WaitCount < beforeWait+2 {
		select {
		case got := <-done:
			t.Fatalf("wait ended before the observed admission retry: %v", got.err)
		case <-timeout.C:
			t.Fatal("wait never made a second read admission attempt")
		case <-tick.C:
		}
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.operation.State != "queued" || got.operation.ID != receipt.ID {
			t.Fatal("wrong recovered result", got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("read recovery exceeded original wait")
	}
	collectionWaitCount(t, e, 0)
	if collectionStoreRows(t, f) != before || len(f.provider.calls) != 0 {
		t.Fatal("read retry mutated state or contacted provider")
	}
}

func TestCollectionTerminalReadFinishingAfterObservationUsesFreshRead(t *testing.T) {
	f, e, scope, receipt := collectionWorkerSetup(t, Selection{[]int64{47}})
	collectionAdvance(t, e)
	f.provider.after = func(c stepCall) error {
		if c.resource == "reviews" {
			return &reviewprovider.Error{Code: "provider_rate_limited", Status: 429, RetryAfterSeconds: 12}
		}
		return nil
	}
	collectionAdvance(t, e)
	paused := collectionWorkerRead(t, e, scope, receipt.ID)
	if paused.State != "paused" || paused.Reason != "rate_limited" {
		t.Fatalf("ordinary provider pause was not retained: %+v", paused)
	}
	db := f.store.DB()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	beforeWait := db.Stats().WaitCount
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	now := time.Now()
	const duration = time.Minute
	var late atomic.Bool
	clock := waitObservationClock{now: func() time.Time {
		if late.Load() {
			return now.Add(duration + time.Nanosecond)
		}
		return now
	}, withDeadline: context.WithDeadline}
	type lateReadResult struct {
		operation Operation
		expired   bool
		err       error
		reads     []bool
	}
	done := make(chan lateReadResult, 1)
	go func() {
		var reads []bool
		got, expired, err := e.waitWithReadAdmission(ctx, scope, receipt.ID, duration,
			func(ctx context.Context, deadline time.Time, read func(context.Context) error) error {
				if err := read(ctx); err != nil {
					return err
				}
				reads = append(reads, deadline.IsZero())
				if !deadline.IsZero() {
					// The first snapshot is already read and its connection
					// released. Change the real operation through its normal API.
					_, err := e.Change(ctx, scope, receipt.ID, "cancel-after-observation", "cancel", paused.Revision)
					return err
				}
				return nil
			}, clock)
		done <- lateReadResult{got, expired, err, reads}
	}()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for db.Stats().WaitCount <= beforeWait {
		select {
		case got := <-done:
			t.Fatalf("wait finished before its authorized read queued: %v", got.err)
		case <-ctx.Done():
			t.Fatal("budgeted read never reached the held pool")
		case <-tick.C:
		}
	}
	// The authorized read has already entered pool admission. Advance only
	// the logical time before it can finish, without expiring its context.
	late.Store(true)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || !got.expired || got.operation.ID != receipt.ID || got.operation.State != "canceled" || got.operation.Revision != paused.Revision+1 ||
			len(got.reads) != 2 || got.reads[0] || !got.reads[1] {
			t.Fatalf("late terminal read bypassed the fresh authorized read: %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("wait did not complete its fresh read")
	}
	collectionWaitCount(t, e, 0)
}

// observerDeadlineContext lets the ordinary retry helper observe a deadline
// deterministically after the local read has returned.
type observerDeadlineContext struct {
	context.Context
}

func (c observerDeadlineContext) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

func TestCollectionWaitPreservesInBudgetTerminalAfterObserverDeadline(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		late, callerCanceled, lifetimeCanceled bool
	}{
		{name: "in_budget"},
		{name: "late", late: true},
		{name: "caller_canceled", callerCanceled: true},
		{name: "lifetime_canceled", lifetimeCanceled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCollectionStoreFixture(t)
			project, worker := f.project(t, "selected/repository")
			scope := f.scope(t, project, worker, f.admin)
			e := f.engine(t)
			receipt := f.enqueue(t, scope, "observer-terminal", Selection{[]int64{47}})
			if _, err := e.Change(t.Context(), scope, receipt.ID, "observer-cancel-terminal", "cancel", receipt.Revision); err != nil {
				t.Fatal(err)
			}
			ctx, cancelCaller := context.WithCancel(t.Context())
			defer cancelCaller()
			lifetime, cancelLifetime := context.WithCancel(t.Context())
			defer cancelLifetime()
			e.waitLifetime = lifetime
			var expire context.CancelFunc
			now := time.Now()
			const duration = time.Minute
			clock := waitObservationClock{now: func() time.Time { return now }, withDeadline: func(parent context.Context, _ time.Time) (context.Context, context.CancelFunc) {
				c, cancel := context.WithCancel(parent)
				expire = cancel
				return observerDeadlineContext{c}, cancel
			}}
			reads := 0
			got, expired, err := e.waitWithReadAdmission(ctx, scope, receipt.ID, duration, func(c context.Context, deadline time.Time, read func(context.Context) error) error {
				return core.RetryReadAdmission(c, deadline, func(readCtx context.Context) error {
					reads++
					if tc.late && !deadline.IsZero() {
						now = deadline
					}
					err := read(readCtx)
					if !deadline.IsZero() && err == nil {
						expire()
						if tc.callerCanceled {
							cancelCaller()
						}
						if tc.lifetimeCanceled {
							cancelLifetime()
						}
					}
					return err
				})
			}, clock)
			if tc.callerCanceled || tc.lifetimeCanceled {
				if err == nil || expired || got.ID != "" || reads != 1 {
					t.Fatalf("terminal result escaped cancellation: %+v expired=%t reads=%d err=%v", got, expired, reads, err)
				}
				return
			}
			wantReads := 1
			if tc.late {
				wantReads = 2
			}
			if err != nil || expired != tc.late || reads != wantReads || got.State != "canceled" || got.ID != receipt.ID {
				t.Fatalf("terminal result handling: %+v expired=%t reads=%d err=%v", got, expired, reads, err)
			}
		})
	}
}
