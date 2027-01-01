package jobs

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func workerTarget(w http.ResponseWriter, r *http.Request, queryCode string, allowed ...string) (string, bool) {
	if _, err := core.QueryKeys(r, queryCode, allowed...); err != nil {
		core.WriteError(w, err)
		return "", false
	}
	worker := r.PathValue("worker_id")
	if !validPrimaryID(worker) {
		core.WriteError(w, core.Fail("validation_failed", "Select a valid worker identity.", 400))
		return "", false
	}
	return worker, true
}

func workerRead[T any](store *core.Store, read func(context.Context, *sql.Tx, string, string) (T, error)) http.HandlerFunc {
	return currentWorkerRead(store, "invalid_query", read)
}

func currentWorkerRead[T any](store *core.Store, queryCode string, read func(context.Context, *sql.Tx, string, string) (T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		worker, ok := workerTarget(w, r, queryCode)
		if !ok {
			return
		}
		var result T
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if err := primaryWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return err
			}
			result, err = read(ctx, tx, scope.ProjectID, worker)
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, result)
	}
}

func workerHistory[T any](store *core.Store, name, query string, scan func(*sql.Rows, *T) (int64, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		worker, ok := workerTarget(w, r, "invalid_query", "limit", "cursor")
		if !ok {
			return
		}
		window, err := historyBounds(store, scope, r, worker, name, "revision")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var result recordPage[T]
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if err := primaryWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return err
			}
			result, err = readRecordPage(ctx, tx, window, query, scan)
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		writeProgressJSON(w, result, maxProgressHistory)
	}
}
