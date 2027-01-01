package jobs

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// These current job reads accept no query fields. Preserve the endpoint's
// response limit and read every field inside one authorized snapshot.
func snapshotRead[T any](store *core.Store, limit int, read func(context.Context, *sql.Tx, string, string) (T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err = core.QueryKeys(r, "invalid_query"); err != nil {
			core.WriteError(w, err)
			return
		}
		var out T
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			out, err = read(ctx, tx, scope.ProjectID, r.PathValue("job_id"))
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if limit > 0 {
			writeProgressJSON(w, out, limit)
			return
		}
		core.WriteJSON(w, http.StatusOK, out)
	}
}
