package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func workerStartupReceipt(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var request struct{}
		if err = core.ReadJSONLimit(w, r, &request, 1024); err != nil {
			core.WriteError(w, err)
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		id := r.PathValue("launch_id")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "worker.startup.receipt", Target: id, Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			var claimed bool
			var at int64
			err := tx.QueryRowContext(ctx, `SELECT s.received_unix,EXISTS(SELECT 1 FROM worker_wake_locations c
				WHERE c.project_id=l.project_id AND c.worker_id=l.worker_id AND c.actor_worker_id=l.worker_id
				AND lower(c.host)=l.host AND c.kind=l.kind AND unixepoch(c.claimed_at)>=l.created_unix
				AND (l.chat_id='' OR c.target=l.chat_id))
				FROM worker_startup_receipts s JOIN worker_launches l ON l.project_id=s.project_id AND l.id=s.launch_id
				WHERE s.project_id=? AND s.launch_id=? AND l.instance_id=? AND l.worker_id=?`,
				scope.ProjectID, id, store.InstanceID(), scope.WorkerID).Scan(&at, &claimed)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, core.Fail("not_found", "This worker has no matching startup request.", http.StatusNotFound)
			}
			if err != nil {
				return nil, err
			}
			if at > 0 {
				return receipt{ID: id, Revision: 1, Outcome: "unchanged"}, nil
			}
			if !claimed {
				return nil, core.Fail("startup_wake_claim_required", "Claim this worker's wake location on its launch host before sending the startup receipt.", http.StatusConflict)
			}
			if _, err = tx.ExecContext(ctx, `UPDATE worker_startup_receipts SET received_unix=? WHERE project_id=? AND launch_id=?`, time.Now().Unix(), scope.ProjectID, id); err != nil {
				return nil, err
			}
			return receipt{ID: id, Revision: 1, Outcome: "updated"}, nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
}
