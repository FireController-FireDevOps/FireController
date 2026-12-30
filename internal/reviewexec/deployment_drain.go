package reviewexec

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// DeploymentDrain is process-local operator state, separate from project policy.
// ActiveDispatches includes preparation and retention, not remote Hosted waits.
type DeploymentDrain struct {
	Draining         bool `json:"draining"`
	ActiveDispatches int  `json:"active_dispatches"`
}

// deploymentDrainLife ends a drain whose deploy was killed: the rollout helper
// reads the status while it waits, and each read renews it. It outlasts the
// switch and the settling of a failed one, which don't read it.
const deploymentDrainLife = 10 * time.Minute

// drainingLocked requires deploymentMu.
func (e *Engine) drainingLocked() bool { return time.Now().Before(e.deploymentDrainUntil) }

func (e *Engine) beginDispatchWork() bool {
	e.deploymentMu.Lock()
	defer e.deploymentMu.Unlock()
	if e.drainingLocked() {
		return false
	}
	e.deploymentActive++
	return true
}

// beginMergeWork is never refused: a drain waits for a merge already under way,
// but a person can merge until the switch itself. Shutdown lets the request
// finish, and its durable reservation makes a retry observe GitHub instead of
// repeating the merge, so no pause is needed for safety.
func (e *Engine) beginMergeWork() {
	e.deploymentMu.Lock()
	defer e.deploymentMu.Unlock()
	e.deploymentActive++
}

func (e *Engine) endDispatchWork() {
	e.deploymentMu.Lock()
	defer e.deploymentMu.Unlock()
	e.deploymentActive--
}
func (e *Engine) deploymentDrain(action string) DeploymentDrain {
	e.deploymentMu.Lock()
	defer e.deploymentMu.Unlock()
	switch action {
	case "begin":
		e.deploymentDrainUntil = time.Now().Add(deploymentDrainLife)
	case "renew":
		if e.drainingLocked() {
			e.deploymentDrainUntil = time.Now().Add(deploymentDrainLife)
		}
	case "cancel":
		e.deploymentDrainUntil = time.Time{}
	}
	return DeploymentDrain{e.drainingLocked(), e.deploymentActive}
}

func (e *Engine) deploymentDrainHTTP(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(e.store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
			core.WriteError(w, err)
			return
		}
		if action == "begin" {
			var body struct{}
			if err = core.ReadJSON(w, r, &body); err != nil {
				core.WriteError(w, err)
				return
			}
		}
		var value DeploymentDrain
		err = e.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			value = e.deploymentDrain(action)
			return nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		core.WriteJSON(w, http.StatusOK, value)
	}
}

func (e *Engine) deploymentResponseHeader(w http.ResponseWriter) {
	if e.deploymentDrain("status").Draining {
		w.Header().Set("X-FC-Deployment-Draining", "true")
	}
}
