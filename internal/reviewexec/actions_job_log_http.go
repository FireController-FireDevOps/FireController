package reviewexec

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func (e *Engine) actionsJobLogHTTP(w http.ResponseWriter, r *http.Request) {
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
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var input struct {
		JobID    *int64          `json:"job_id"`
		Offset   json.RawMessage `json:"offset,omitempty"`
		ScanFrom json.RawMessage `json:"scan_from,omitempty"`
	}
	err = readActionsDiagnosticJSON(w, r, &input)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if input.JobID == nil || input.Offset != nil && input.ScanFrom != nil {
		core.WriteError(w, invalid())
		return
	}
	offset, scanFrom := int64(-1), int64(-1)
	for _, field := range []struct {
		raw    json.RawMessage
		target *int64
	}{{input.Offset, &offset}, {input.ScanFrom, &scanFrom}} {
		if field.raw == nil {
			continue
		}
		var value *int64
		if json.Unmarshal(field.raw, &value) != nil || value == nil || *value < 0 {
			core.WriteError(w, invalid())
			return
		}
		*field.target = *value
	}
	result, err := e.ObserveActionsJobLog(r.Context(), scope, *input.JobID, offset, scanFrom)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, result)
}
