package reviewexec

import (
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func (e *Engine) readPolicyHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	query, err := core.QueryKeys(r, "validation_failed", "view")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if query.Has("view") {
		if query.Get("view") != "effective_round_defaults" {
			core.WriteError(w, invalid())
			return
		}
		record, err := e.ReadEffectivePolicy(r.Context(), scope)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, record)
		return
	}
	record, err := e.ReadPolicy(r.Context(), scope)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, record)
}
