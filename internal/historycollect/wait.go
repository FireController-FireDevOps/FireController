package historycollect

import (
	"context"
	"errors"
	"time"

	"github.com/benhook1013/FireController/internal/core"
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
	failure := &core.Error{Code: "overloaded", Message: "The collection wait was canceled; its operation is unchanged.", Status: 503}
	if errors.Is(context.Cause(ctx), errWaitLifetime) {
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

// Wait subscribes before reading, so completion between admission and the first
// read cannot be missed. Cancellation detaches only this waiter. The operation
// remains durable and reads recheck current project write and worker binding.
func (e *Engine) Wait(ctx context.Context, scope core.Scope, id string, duration time.Duration) (Operation, error) {
	value, _, err := e.waitWithReadAdmission(ctx, scope, id, duration, core.RetryReadAdmission)
	return value, err
}

func (e *Engine) waitWithReadAdmission(ctx context.Context, scope core.Scope, id string, duration time.Duration, retryRead func(context.Context, time.Time, func(context.Context) error) error) (Operation, bool, error) {
	if ctx == nil || !operationPattern.MatchString(id) || scope.PrincipalID == "" || duration < 0 || duration > 900*time.Second {
		return Operation{}, false, invalid()
	}
	deadline := time.Now().Add(duration)
	waitCtx, cleanup := e.waitContext(ctx)
	defer cleanup()
	read := func(attemptCtx context.Context, retryUntil time.Time) (Operation, error) {
		if waitCtx.Err() != nil {
			return Operation{}, waitCanceled(waitCtx)
		}
		var value Operation
		err := retryRead(attemptCtx, retryUntil, func(readCtx context.Context) error {
			var readErr error
			value, readErr = e.Read(readCtx, scope, id)
			return readErr
		})
		if waitCtx.Err() != nil {
			return Operation{}, waitCanceled(waitCtx)
		}
		return value, err
	}
	// A current read after observation expiry is still required for
	// authorization, but it cannot supply an in-budget terminal result.
	readAfterExpiry := func() (Operation, bool, error) {
		value, err := read(waitCtx, time.Time{})
		return value, true, err
	}
	if duration == 0 {
		value, err := read(waitCtx, time.Time{})
		return value, false, err
	}
	if waitCtx.Err() != nil {
		return Operation{}, false, waitCanceled(waitCtx)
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
	observationCtx, cancelObservation := context.WithDeadline(waitCtx, deadline)
	defer cancelObservation()
	for {
		value, err := read(observationCtx, deadline)
		if waitCtx.Err() != nil {
			return Operation{}, false, waitCanceled(waitCtx)
		}
		if observationCtx.Err() != nil || !time.Now().Before(deadline) && core.IsReadAdmissionOverload(err) {
			return readAfterExpiry()
		}
		if err != nil {
			return Operation{}, false, err
		}
		if value.State == "completed" || value.State == "paused" || value.State == "canceled" {
			return value, false, nil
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
