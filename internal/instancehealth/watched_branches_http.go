package instancehealth

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func readWatchedBranches(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var out core.WatchedBranches
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			out, err = core.ReadWatchedBranches(ctx, tx, scope.ProjectID)
			return err
		})
		respond(w, out, err)
	}
}
