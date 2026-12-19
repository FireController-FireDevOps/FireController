package reviewexec

import (
	"errors"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type queueSortingView struct {
	ProjectID string `json:"project_id"`
	Revision  int64  `json:"revision"`
	Mode      string `json:"mode"`
	Writable  bool   `json:"writable"`
	Reason    string `json:"reason,omitempty"`
}

func (e *Engine) queueSortingHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	c, err := e.ReadExecutionConfiguration(r.Context(), scope)
	if err != nil {
		var failure *core.Error
		if errors.As(err, &failure) && failure.Code == "reviews_unconfigured" {
			core.WriteJSON(w, http.StatusOK, queueSortingView{ProjectID: scope.ProjectID, Mode: "auto", Reason: "reviews_unconfigured"})
			return
		}
		core.WriteError(w, err)
		return
	}
	out := queueSortingView{ProjectID: scope.ProjectID, Revision: c.Revision, Mode: queueSortMode(Configuration{QueueSortMode: c.QueueSortMode}), Writable: e.queueSortingWrites}
	if !out.Writable {
		out.Reason = "compatible_backup_and_rollback_readers_required"
	}
	core.WriteJSON(w, 200, out)
}
