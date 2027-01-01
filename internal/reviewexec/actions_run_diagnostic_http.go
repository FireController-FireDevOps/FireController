package reviewexec

import (
	"context"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func (e *Engine) actionsRunDiagnosticHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	if err := operationResponseDeadlineAt(w, started.Add(actionsDiagnosticBudget+5*time.Second)); err != nil {
		core.WriteError(w, err)
		return
	}
	lifetime, cleanup := e.resultWaitContext(r.Context())
	defer cleanup()
	ctx, cancel := context.WithDeadline(lifetime, started.Add(actionsDiagnosticBudget))
	defer cancel()
	r = r.WithContext(ctx)
	scope, err := apiroutes.AuthorizeWithLifetime(e.store, r, lifetime)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var input struct {
		RunID      *int64 `json:"run_id"`
		RunAttempt *int64 `json:"run_attempt"`
		Limit      *int   `json:"limit"`
		Wait       int    `json:"wait_seconds"`
	}
	err = readActionsDiagnosticJSON(w, r, &input)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if input.RunID == nil || input.RunAttempt == nil || input.Limit == nil {
		core.WriteError(w, invalid())
		return
	}
	if input.Wait < 0 || input.Wait > 900 {
		core.WriteError(w, invalid())
		return
	}
	if input.Wait > 0 {
		// Setup has its own deadline. After the final read, reserve two
		// seconds of the response margin for the authorization recheck.
		finalRead := time.Now().Add(time.Duration(input.Wait)*time.Second + actionsDiagnosticBudget)
		if err := operationResponseDeadlineAt(w, finalRead.Add(5*time.Second)); err != nil {
			core.WriteError(w, err)
			return
		}
		waitCtx, cancelWait := context.WithDeadline(lifetime, finalRead.Add(2*time.Second))
		defer cancelWait()
		// End setup now. Worker contact lasts until the handler returns or is canceled.
		cancel()
		r = r.WithContext(waitCtx)
	}
	result, err := e.WaitActionsRunDiagnostic(r.Context(), scope, *input.RunID, *input.RunAttempt, *input.Limit, input.Wait)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, result)
}
