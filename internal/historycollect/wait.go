package historycollect

import (
	"context"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type waiter struct {
	principal string
	changed   chan struct{}
	observed  bool // protected by waitMu; subscribed readers may not yet be waiting
}

func (e *Engine) notify(id string) {
	e.waitMu.Lock()
	defer e.waitMu.Unlock()
	for w := range e.waiters[id] {
		select {
		case w.changed <- struct{}{}:
		default:
		}
	}
}

var errWaitLifetime = errors.New("collection wait lifetime ended")

func (e *Engine) waitContext(ctx context.Context) (context.Context, func()) {
	waitCtx, cancel := context.WithCancelCause(ctx)
	if e.waitLifetime == nil {
		return waitCtx, func() { cancel(context.Canceled) }
	}
	if e.waitLifetime.Err() != nil {
		cancel(errWaitLifetime)
	}
	stop := context.AfterFunc(e.waitLifetime, func() { cancel(errWaitLifetime) })
	return waitCtx, func() { stop(); cancel(context.Canceled) }
}

func waitCanceled(ctx context.Context) error {
	return waitCancellation(context.Cause(ctx))
}

func waitCancellation(cause error) error {
	failure := &core.Error{Code: "overloaded", Message: "The collection wait was canceled; its operation is unchanged.", Status: 503}
	if errors.Is(cause, errWaitLifetime) {
		failure.Details = map[string]string{"reason": "collection_wait_lifetime"}
	}
	return failure
}

// Only observer shutdown can return the already committed receipt. Caller
// cancellation and failed current authorization retain the recovery error.
func (e *Engine) acceptedWaitDetached(ctx context.Context, scope core.Scope, id string, err error) (bool, error) {
	var failure *core.Error
	if ctx.Err() != nil || !errors.As(err, &failure) || failure.Code != "overloaded" {
		return false, err
	}
	details, ok := failure.Details.(map[string]string)
	if !ok || details["reason"] != "collection_wait_lifetime" {
		return false, err
	}
	if _, authErr := e.Read(ctx, scope, id); authErr != nil {
		return false, authErr
	}
	if ctx.Err() != nil {
		return false, err
	}
	return true, nil
}

func observableTerminalCollectionState(state string) bool {
	return state == "completed" || state == "paused" || state == "canceled"
}

// Wait subscribes before reading, so completion between admission and the first
// read cannot be missed. Cancellation detaches only this waiter. The operation
// remains durable and reads recheck current project write and worker binding.
func (e *Engine) Wait(ctx context.Context, scope core.Scope, id string, duration time.Duration) (Operation, error) {
	value, _, err := e.waitWithReadAdmission(ctx, scope, id, duration, core.RetryReadAdmission)
	return value, err
}

// The default uses Go's monotonic clock. Tests can expire the observation
// independently of the caller and service lifetime after a read joins the pool.
type waitObservationClock struct {
	now          func() time.Time
	withDeadline func(context.Context, time.Time) (context.Context, context.CancelFunc)
}

func (e *Engine) waitWithReadAdmission(ctx context.Context, scope core.Scope, id string, duration time.Duration, retryRead func(context.Context, time.Time, func(context.Context) error) error, clocks ...waitObservationClock) (Operation, bool, error) {
	if ctx == nil || !operationPattern.MatchString(id) || scope.PrincipalID == "" || duration < 0 || duration > 900*time.Second {
		return Operation{}, false, invalid()
	}
	clock := waitObservationClock{now: time.Now, withDeadline: context.WithDeadline}
	if len(clocks) != 0 {
		clock = clocks[0]
	}
	deadline := clock.now().Add(duration)
	waitCtx, cleanup := e.waitContext(ctx)
	defer cleanup()
	stopped := func() error {
		if ctx.Err() != nil {
			return waitCanceled(ctx)
		}
		if waitCtx.Err() != nil {
			return waitCanceled(waitCtx)
		}
		// The service AfterFunc may not yet have propagated to waitCtx.
		if e.waitLifetime != nil && e.waitLifetime.Err() != nil {
			return waitCancellation(errWaitLifetime)
		}
		return nil
	}
	read := func(attemptCtx context.Context, retryUntil time.Time) (Operation, time.Time, error) {
		if err := stopped(); err != nil {
			return Operation{}, time.Time{}, err
		}
		var value Operation
		var finished time.Time
		var readSucceeded bool
		err := retryRead(attemptCtx, retryUntil, func(readCtx context.Context) error {
			var readErr error
			value, readErr = e.Read(readCtx, scope, id)
			finished = clock.now()
			readSucceeded = readErr == nil
			return readErr
		})
		if err := stopped(); err != nil {
			return Operation{}, time.Time{}, err
		}
		// The generic retry helper returns the context error even when its
		// last read succeeded. Only an observer-only deadline may mask an
		// independently authorized terminal result that finished in budget.
		if errors.Is(err, context.DeadlineExceeded) && errors.Is(attemptCtx.Err(), context.DeadlineExceeded) &&
			readSucceeded && !retryUntil.IsZero() && finished.Before(retryUntil) && observableTerminalCollectionState(value.State) {
			return value, finished, nil
		}
		if err != nil || finished.IsZero() {
			finished = clock.now()
		}
		return value, finished, err
	}
	// A current read after observation expiry is still required for
	// authorization, but it cannot supply an in-budget terminal result.
	readAfterExpiry := func() (Operation, bool, error) {
		value, _, err := read(waitCtx, time.Time{})
		return value, true, err
	}
	if duration == 0 {
		value, _, err := read(waitCtx, time.Time{})
		return value, false, err
	}
	if err := stopped(); err != nil {
		return Operation{}, false, err
	}
	w := &waiter{principal: scope.PrincipalID, changed: make(chan struct{}, 1)}
	e.waitMu.Lock()
	if e.waitCount >= 256 || e.principals[w.principal] >= 8 {
		e.waitMu.Unlock()
		return Operation{}, false, &core.Error{Code: "overloaded", Message: "Too many collection waits are open; read the retained operation.", Status: 503, Details: map[string]string{"reason": "collection_wait_capacity"}}
	}
	if e.waiters[id] == nil {
		e.waiters[id] = make(map[*waiter]struct{})
	}
	e.waiters[id][w] = struct{}{}
	e.waitCount++
	e.principals[w.principal]++
	e.waitMu.Unlock()
	defer func() {
		e.waitMu.Lock()
		defer e.waitMu.Unlock()
		delete(e.waiters[id], w)
		if len(e.waiters[id]) == 0 {
			delete(e.waiters, id)
		}
		e.waitCount--
		e.principals[w.principal]--
		if e.principals[w.principal] == 0 {
			delete(e.principals, w.principal)
		}
	}()
	// The selected wait bounds each pending read as well as retry starts.
	// On observation expiry only, a single fresh read uses the ordinary
	// response headroom, still under caller and service lifetime authority.
	observationCtx, cancelObservation := clock.withDeadline(waitCtx, deadline)
	defer cancelObservation()
	for {
		// A notification can win the select at the deadline, before the
		// observation context's timer has propagated its cancellation.
		if !clock.now().Before(deadline) || observationCtx.Err() != nil {
			return readAfterExpiry()
		}
		value, finished, err := read(observationCtx, deadline)
		if err := stopped(); err != nil {
			return Operation{}, false, err
		}
		inBudget := finished.Before(deadline)
		terminal := observableTerminalCollectionState(value.State)
		if err == nil && inBudget && terminal {
			return value, false, nil
		}
		if observationCtx.Err() != nil || !inBudget && (err == nil || core.IsReadAdmissionOverload(err)) {
			return readAfterExpiry()
		}
		if err != nil {
			return Operation{}, false, err
		}
		e.waitMu.Lock()
		w.observed = true
		e.waitMu.Unlock()
		select {
		case <-waitCtx.Done():
			return Operation{}, false, waitCanceled(waitCtx)
		case <-observationCtx.Done():
			return readAfterExpiry()
		case <-w.changed:
		}
	}
}
