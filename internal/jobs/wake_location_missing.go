package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

type missingWakeChat struct {
	Kind       string `json:"kind"`
	Host       string `json:"host"`
	Target     string `json:"target"`
	LastTarget string `json:"last_target,omitempty"`
}

// reportMissingWakeChat lets the wake helper say that the claimed chat does not
// exist on its machine. The project's coordinator hears once per claim, since
// only the worker or whoever runs it can correct the address. The claim itself
// stays: a helper never decides where a worker lives.
func reportMissingWakeChat(store *core.Store) http.HandlerFunc {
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
		var req missingWakeChat
		if err = core.ReadJSON(w, r, &req); err != nil {
			core.WriteError(w, err)
			return
		}
		if req.Kind == "routine" || !validWakeClaim(wakeLocationClaim{Kind: req.Kind, Host: req.Host, Target: req.Target}) || req.LastTarget != "" && !wakeToken(req.LastTarget, 200) {
			core.WriteError(w, core.Fail("validation_failed", "Supply the claimed codex or claude kind, host and target, and optionally the last target that worked.", 400))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "workers.wake_location.missing", Target: worker, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if err := activePrimaryWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return nil, err
			}
			current, err := readWakeLocation(ctx, tx, scope.ProjectID, worker)
			if err != nil {
				return nil, err
			}
			value := receipt{ID: worker, Revision: current.Revision, Outcome: "unchanged"}
			if current.Kind != req.Kind || !strings.EqualFold(current.Host, req.Host) || current.Target != req.Target {
				return value, nil // claimed again since; the report is out of date
			}
			value.Outcome = "reported"
			var name string
			if err := tx.QueryRowContext(ctx, `SELECT name FROM workers WHERE project_id=? AND id=?`, scope.ProjectID, worker).Scan(&name); err != nil {
				return nil, err
			}
			wakes := "The wake is pending. The helper did not deliver it to a previous chat."
			if req.LastTarget != "" {
				wakes = fmt.Sprintf("The wake reached the last working chat, %s. For host wakes, the helper checks current approval of the original claim.", req.LastTarget)
			}
			body := fmt.Sprintf("Worker %s (%s) claimed its wake-ups for %s chat %s on %s, but that chat does not exist there. The ID was probably mistyped. %s Ask it to claim again with worker_wake_location_claim, copying its real chat ID.", name, worker, current.Kind, current.Target, current.Host, wakes)
			messageKey := fmt.Sprintf("wake-chat-missing:%s:%d:%s", worker, current.Revision, current.ClaimedAt)
			coordinator, err := inbox.RoleHolder(ctx, tx, scope.ProjectID, inbox.RoleCoordinator)
			if err != nil {
				return nil, err
			}
			if coordinator == "" || coordinator == worker && req.LastTarget == "" {
				// Nobody else in the project can read it.
				return value, inbox.NotifyOperators(ctx, tx, scope.PrincipalID, messageKey, body+" Project: "+scope.ProjectID+".")
			}
			_, err = inbox.PublishControllerMessageOnce(ctx, tx, core.Scope{ProjectID: scope.ProjectID, PrincipalID: scope.PrincipalID}, messageKey, coordinator, body)
			return value, err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, result)
	}
}
