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
			var claimed, current bool
			var at int64
			err := tx.QueryRowContext(ctx, `SELECT s.received_unix,EXISTS(SELECT 1 FROM worker_wake_locations c
				WHERE c.project_id=l.project_id AND c.worker_id=l.worker_id AND (c.actor_worker_id=l.worker_id OR (l.chat_id=c.target AND l.state IN ('claimed','started') AND EXISTS(
    SELECT 1 FROM worker_host_wake_claims h WHERE h.project_id=c.project_id AND h.worker_id=c.worker_id)))
				AND lower(c.host)=l.host AND c.kind=l.kind AND unixepoch(c.claimed_at)>=l.created_unix
				AND (l.chat_id='' OR c.target=l.chat_id)),
                CASE WHEN l.launch_json='' OR l.state='pending' THEN 1
                WHEN l.state IN ('claimed','started') AND json_valid(l.launch_json) THEN EXISTS(
                   SELECT 1 FROM jobs j WHERE j.project_id=l.project_id AND j.id=l.job_id AND j.worker_id=l.worker_id
                   AND j.status='active' AND j.revision=json_extract(l.launch_json,'$.verified_job_revision')
                   AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=j.project_id AND r.worker_id=j.worker_id)
                   AND NOT EXISTS(SELECT 1 FROM worker_pause_state p WHERE p.project_id=j.project_id AND p.worker_id=j.worker_id AND p.paused<>0))
                 ELSE 0 END
				FROM worker_startup_receipts s JOIN worker_launches l ON l.project_id=s.project_id AND l.id=s.launch_id
				WHERE s.project_id=? AND s.launch_id=? AND l.instance_id=? AND l.worker_id=?`,
				scope.ProjectID, id, store.InstanceID(), scope.WorkerID).Scan(&at, &claimed, &current)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, core.Fail("not_found", "This worker has no matching startup request.", http.StatusNotFound)
			}
			if err != nil {
				return nil, err
			}
			if !current {
				return nil, core.Fail("launch_claim_unavailable", "The startup assignment changed; do not start the job.", 409)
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
		// Recovery with the original idempotency key must not turn an old
		// receipt into authority for an assignment that changed in the interim.
		var fresh bool
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT EXISTS(
          SELECT 1 FROM worker_launches l WHERE l.project_id=? AND l.instance_id=? AND l.id=? AND l.worker_id=? AND (
             l.launch_json='' OR l.state='pending' OR (l.state IN ('claimed','started') AND json_valid(l.launch_json) AND EXISTS(
                SELECT 1 FROM jobs j JOIN worker_wake_locations c ON c.project_id=j.project_id AND c.worker_id=j.worker_id AND c.target=l.chat_id
                 AND c.kind=l.kind AND lower(c.host)=l.host
                WHERE j.project_id=l.project_id AND j.id=l.job_id AND j.worker_id=l.worker_id AND j.status='active'
                AND j.revision=json_extract(l.launch_json,'$.verified_job_revision')
                AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=l.project_id AND r.worker_id=l.worker_id)
                AND NOT EXISTS(SELECT 1 FROM worker_pause_state p WHERE p.project_id=l.project_id AND p.worker_id=l.worker_id AND p.paused<>0)
             ))
          ))`, scope.ProjectID, store.InstanceID(), id, scope.WorkerID).Scan(&fresh)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if !fresh {
			core.WriteError(w, core.Fail("launch_claim_unavailable", "The startup assignment or wake target changed; do not start the job.", 409))
			return
		}
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
}
