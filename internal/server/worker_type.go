package server

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/workermodel"
)

// Earlier CLI and MCP clients reject fields they do not know.
func readsWorkerLifecycle(r *http.Request) bool {
	return r.Header.Get("X-FC-Worker-Lifecycle") == "1"
}

func workerListForClient(r *http.Request, values []workerValue) []workerValue {
	if !readsWorkerLifecycle(r) {
		for i := range values {
			values[i].WorkerType = ""
		}
	}
	return values
}

const workerTypeSQL = `coalesce((SELECT worker_type FROM worker_lifecycles WHERE project_id=w.project_id AND worker_id=w.id),'')`

func (a *api) setWorkerType(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var req struct {
		WorkerType         string  `json:"worker_type"`
		ExpectedWorkerType *string `json:"expected_worker_type"`
	}
	if err := core.ReadJSON(w, r, &req); err != nil {
		core.WriteError(w, err)
		return
	}
	if !workermodel.ValidType(req.WorkerType) || req.ExpectedWorkerType == nil || (*req.ExpectedWorkerType != "" && !workermodel.ValidType(*req.ExpectedWorkerType)) {
		core.WriteError(w, core.Fail("validation_failed", workermodel.TypeRequired+" Supply the current expected_worker_type, or an empty string for an untyped worker.", 400))
		return
	}
	key, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	worker := r.PathValue("worker_id")
	raw, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "workers.type", Target: worker, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if err := core.CheckWorker(ctx, tx, scope.ProjectID, worker); err != nil {
			return nil, err
		}
		var current string
		if err := tx.QueryRowContext(ctx, `SELECT `+workerTypeSQL+` FROM workers w WHERE w.project_id=? AND w.id=?`, scope.ProjectID, worker).Scan(&current); err != nil {
			return nil, err
		}
		if current != *req.ExpectedWorkerType {
			return nil, core.Fail("worker_type_changed", "Reload the worker before changing its type.", http.StatusConflict)
		}
		if current != req.WorkerType {
			if err := core.SetWorkerType(ctx, tx, scope, worker, req.WorkerType); err != nil {
				return nil, err
			}
			if err := core.AppendEvent(ctx, tx, scope, "workers.type_changed", worker, 1, map[string]string{"worker_id": worker, "worker_type": req.WorkerType}); err != nil {
				return nil, err
			}
		}
		return map[string]string{"id": worker, "worker_type": req.WorkerType}, nil
	})
	complete(w, raw, err)
}
