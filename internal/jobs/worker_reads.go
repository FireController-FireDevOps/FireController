package jobs

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func workerTarget(w http.ResponseWriter, r *http.Request, allowed ...string) (string, bool) {
	if _, err := core.QueryKeys(r, "invalid_query", allowed...); err != nil {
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
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		worker, ok := workerTarget(w, r)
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

type revisionPage[T any] struct {
	Items   []T    `json:"items"`
	Cursor  string `json:"cursor,omitempty"`
	HasMore bool   `json:"has_more"`
}

func workerHistory[T any](store *core.Store, name, query string, scan func(*sql.Rows, *T) (int64, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		worker, ok := workerTarget(w, r, "limit", "cursor")
		if !ok {
			return
		}
		limit, err := core.PageLimit(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		filter := name + ":" + scope.ProjectID + ":" + worker + ":revision-desc"
		before, err := progressCursor(store, scope, filter, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		result := revisionPage[T]{Items: make([]T, 0, limit)}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if err := primaryWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return err
			}
			statement := query
			args := []any{scope.ProjectID, worker}
			if before > 0 {
				statement += ` AND revision<?`
				args = append(args, before)
			}
			rows, err := tx.QueryContext(ctx, statement+` ORDER BY revision DESC LIMIT ?`, append(args, limit+1)...)
			if err != nil {
				return err
			}
			defer rows.Close()
			var last int64
			for rows.Next() {
				// The extra row belongs to the next page. Do not scan or validate it here.
				if len(result.Items) == limit {
					result.HasMore = true
					break
				}
				var entry T
				last, err = scan(rows, &entry)
				if err != nil {
					return err
				}
				result.Items = append(result.Items, entry)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if result.HasMore {
				result.Cursor = store.Cursor(scope, filter, strconv.FormatInt(last, 10))
			}
			return nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		writeProgressJSON(w, result, maxProgressHistory)
	}
}
