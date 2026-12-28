package reviewexec

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const actionsRunWaitLimit = 64

type actionsRunKey struct{ repositoryID, runID int64 }

// actionsRunWaits holds callers waiting for one workflow run to end. A wake is
// only a hint: every caller reads the run afresh under its own authorization.
type actionsRunWaits struct {
	mu      sync.Mutex
	count   int
	waiting map[actionsRunKey]map[chan struct{}]struct{}
}

func (w *actionsRunWaits) join(key actionsRunKey) (<-chan struct{}, func(), bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.count >= actionsRunWaitLimit {
		return nil, nil, false
	}
	if w.waiting == nil {
		w.waiting = map[actionsRunKey]map[chan struct{}]struct{}{}
	}
	if w.waiting[key] == nil {
		w.waiting[key] = map[chan struct{}]struct{}{}
	}
	ended := make(chan struct{}, 1)
	w.waiting[key][ended] = struct{}{}
	w.count++
	return ended, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		delete(w.waiting[key], ended)
		if len(w.waiting[key]) == 0 {
			delete(w.waiting, key)
		}
		w.count--
	}, true
}

func (w *actionsRunWaits) wake(key actionsRunKey) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for ended := range w.waiting[key] {
		select {
		case ended <- struct{}{}:
		default:
		}
	}
}

// actionsRunPace spaces the reads of one wait. GitHub's webhook normally ends
// it; the slow reread covers a missed webhook or a repository without one.
type actionsRunPace struct{ reread, retry, readBudget time.Duration }

var defaultActionsRunPace = actionsRunPace{reread: 2 * time.Minute, retry: 5 * time.Second}

// GitHub can still report a run as unfinished just after its completed event.
const actionsRunSettleReads = 3

// WaitActionsRunDiagnostic reads the exact run attempt and, while it has not
// ended, waits up to waitSeconds for GitHub to report that it has. At the
// deadline it returns the last observation marked TimedOut.
func (e *Engine) WaitActionsRunDiagnostic(ctx context.Context, scope core.Scope, runID, attempt int64, limit, waitSeconds int) (ActionsRunDiagnostic, error) {
	if waitSeconds < 0 || waitSeconds > 900 {
		return ActionsRunDiagnostic{}, invalid()
	}
	if waitSeconds == 0 {
		return e.ObserveActionsRunDiagnostic(ctx, scope, runID, attempt, limit)
	}
	return e.waitActionsRun(ctx, scope, runID, attempt, limit, time.Duration(waitSeconds)*time.Second, defaultActionsRunPace)
}

func (e *Engine) waitActionsRun(ctx context.Context, scope core.Scope, runID, attempt int64, limit int, wait time.Duration, pace actionsRunPace) (ActionsRunDiagnostic, error) {
	if ctx == nil || e == nil || e.store == nil {
		return ActionsRunDiagnostic{}, invalid()
	}
	if pace.readBudget == 0 {
		pace.readBudget = actionsDiagnosticBudget
	}
	deadline := time.Now().Add(wait)
	binding, _, err := e.actionsBinding(ctx, scope)
	if err != nil {
		return ActionsRunDiagnostic{}, err
	}
	// Join before the first read, so a run ending during it is not missed.
	ended, leave, ok := e.actionsRunWaits.join(actionsRunKey{binding.repositoryID, runID})
	if !ok {
		return ActionsRunDiagnostic{}, actionsDiagnosticBusy()
	}
	defer leave()
	var last *ActionsRunDiagnostic
	settling := 0
	for {
		// The shared reader reports the same error for an expired read
		// and an unavailable binding. Only the former permits a fallback.
		readCtx, cancel := context.WithTimeout(ctx, pace.readBudget)
		value, err := e.observeActionsRunDiagnostic(readCtx, scope, runID, attempt, limit, &binding)
		var failure *core.Error
		expired := readCtx.Err() == context.DeadlineExceeded && errors.As(err, &failure) &&
			failure.Code == "actions_diagnostic_unavailable" && failure.Details == nil
		cancel()
		if ctx.Err() != nil {
			return ActionsRunDiagnostic{}, resultWaitCanceled(ctx, "The wait for this Actions run was canceled; the run is unaffected.")
		}
		delay := pace.reread
		switch {
		case err == nil && value.Run.Status == "completed":
			return value, nil
		case err == nil:
			last = &value
			if settling > 0 {
				settling--
				delay = pace.retry
			}
		case actionsRunReadPassing(err):
			delay = pace.retry
		case last == nil || (!expired && !actionsRunProviderInterrupted(err)):
			return ActionsRunDiagnostic{}, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if last == nil {
				return ActionsRunDiagnostic{}, err
			}
			return e.actionsRunTimeout(ctx, scope, binding, *last)
		}
		timer := time.NewTimer(min(delay, remaining))
		select {
		case <-ctx.Done():
		case <-ended:
			settling = actionsRunSettleReads
		case <-timer.C:
		}
		timer.Stop()
	}
}

// A busy or interrupted final read can leave an earlier observation in hand.
// Recheck its authority even when no provider permit is available.
func (e *Engine) actionsRunTimeout(ctx context.Context, scope core.Scope, original actionsDiagnosticBinding, last ActionsRunDiagnostic) (ActionsRunDiagnostic, error) {
	current, _, err := e.actionsBinding(ctx, scope)
	if err != nil {
		return ActionsRunDiagnostic{}, err
	}
	if current != original || ctx.Err() != nil {
		return ActionsRunDiagnostic{}, actionsDiagnosticUnavailable()
	}
	last.TimedOut = true
	return last, nil
}

func actionsRunFailureReason(err error) string {
	var failure *core.Error
	if !errors.As(err, &failure) {
		return ""
	}
	if failure.Code == "actions_diagnostic_busy" {
		return failure.Code
	}
	details, _ := failure.Details.(map[string]string)
	return details["reason"]
}

// actionsRunReadPassing reports a refusal that clears within seconds: another
// read held the permit, or the run changed state while it was being read.
func actionsRunReadPassing(err error) bool {
	reason := actionsRunFailureReason(err)
	return reason == "actions_diagnostic_busy" || reason == "provider_observation_changed"
}

// actionsRunProviderInterrupted reports a GitHub interruption that should not
// end a wait which has already seen the run.
func actionsRunProviderInterrupted(err error) bool {
	reason := actionsRunFailureReason(err)
	return reason == "provider_unavailable" || reason == "provider_rate_limited"
}
