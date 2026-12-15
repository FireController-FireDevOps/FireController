package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/benhook1013/FireController/internal/core"
)

// wakeLocation is where a worker's agent last said it lives, so a local wake
// helper knows which chat to wake. Last claim wins; see docs/worker-wake.md.
type wakeLocation struct {
	WorkerID        string `json:"worker_id"`
	Revision        int64  `json:"revision"`
	Kind            string `json:"kind,omitempty"`
	Host            string `json:"host,omitempty"`
	Target          string `json:"target,omitempty"`
	ClaimedAt       string `json:"claimed_at,omitempty"`
	HostWake        bool   `json:"host_wake,omitempty"`
	ActorWorkerID   string `json:"-"`
	ClaimGeneration int64  `json:"claim_generation,omitempty"`
}

type wakeLocationClaim struct {
	Kind     string `json:"kind"`
	Host     string `json:"host"`
	Target   string `json:"target"`
	HostWake bool   `json:"host_wake,omitempty"`
}

func wakeToken(value string, max int) bool {
	if value == "" || len(value) > max {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-:", r)) {
			return false
		}
	}
	return true
}

// Canonicalize only an already valid ASCII wake host. Unicode case
// folding must not turn a different spelling into an accepted token.
func canonicalWakeHost(host string) string {
	if !wakeToken(host, 253) {
		return ""
	}
	return strings.ToLower(host)
}

// Retained Codex locations use the historical token grammar for maintenance
// only. Enrollment, approval, and delivery require the stricter predicate.
func validStoredCodexWakeLocation(c wakeLocationClaim) bool {
	return c.Kind == "codex" && wakeToken(c.Host, 253) && wakeToken(c.Target, 200)
}

func validWakeClaim(c wakeLocationClaim) bool {
	return validStoredCodexWakeLocation(c) && !strings.HasPrefix(c.Target, "-")
}

func readWakeLocation(ctx context.Context, tx *sql.Tx, project, worker string) (wakeLocation, error) {
	result := wakeLocation{WorkerID: worker}
	err := tx.QueryRowContext(ctx, `SELECT revision,kind,host,target,claimed_at,actor_worker_id,COALESCE((
            SELECT h.generation FROM worker_host_wake_claims h WHERE h.project_id=l.project_id AND h.worker_id=l.worker_id),0),EXISTS(
            SELECT 1 FROM worker_host_wake_claims h JOIN worker_host_wake_approvals a
              ON a.project_id=h.project_id AND a.worker_id=h.worker_id AND a.generation=h.generation
            WHERE h.project_id=l.project_id AND h.worker_id=l.worker_id AND a.host=lower(l.host) AND a.target=l.target)
            FROM worker_wake_locations l WHERE project_id=? AND worker_id=?`, project, worker).Scan(&result.Revision, &result.Kind, &result.Host, &result.Target, &result.ClaimedAt, &result.ActorWorkerID, &result.ClaimGeneration, &result.HostWake)
	if errors.Is(err, sql.ErrNoRows) {
		return wakeLocation{WorkerID: worker}, nil
	}
	if err != nil {
		return wakeLocation{}, err
	}
	location := wakeLocationClaim{Kind: result.Kind, Host: result.Host, Target: result.Target}
	if result.Revision < 1 || result.Kind == "codex" && !validStoredCodexWakeLocation(location) {
		return wakeLocation{}, core.Fail("storage_unavailable", "Stored wake location is unavailable.", http.StatusInternalServerError)
	}
	result.HostWake = result.HostWake && validWakeClaim(location)
	return result, nil
}

func wakeLocationWorker(w http.ResponseWriter, r *http.Request) (string, bool) {
	if _, err := core.QueryKeys(r, "invalid_query"); err != nil {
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

func requireWakeSelf(worker string, scope core.Scope) error {
	if scope.WorkerID != worker || scope.BrowserSession() {
		return core.Fail("forbidden", "Only the bound worker can use its own Codex wake location.", 403)
	}
	return nil
}

// Wake enrollment requires the current connector's exact worker binding,
// not merely a worker selected for request attribution.
func requireBoundWakeWorker(ctx context.Context, tx *sql.Tx, scope core.Scope) error {
	bound, err := core.IsBoundConnectorWorker(ctx, tx, scope)
	if err != nil {
		return err
	}
	if !bound {
		return core.Fail("forbidden", "An exact worker-bound credential is required for Codex wake enrollment.", 403)
	}
	return nil
}

func getWakeLocation(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := store.Scope(r, "read")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		worker, ok := wakeLocationWorker(w, r)
		if !ok {
			return
		}
		if err = requireWakeSelf(worker, scope); err != nil {
			core.WriteError(w, err)
			return
		}
		var result wakeLocation
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if err := requireBoundWakeWorker(ctx, tx, scope); err != nil {
				return err
			}
			if err := activePrimaryWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return err
			}
			result, err = readWakeLocation(ctx, tx, scope.ProjectID, worker)
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, result)
	}
}

// claimWakeLocation records where the worker's agent lives now. There is no
// revision guard: the newest claim wins, and an identical claim is unchanged.
func claimWakeLocation(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := store.Scope(r, "write")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		worker, ok := wakeLocationWorker(w, r)
		if !ok {
			return
		}
		if err = requireWakeSelf(worker, scope); err != nil {
			core.WriteError(w, err)
			return
		}
		var req wakeLocationClaim
		if err = core.ReadJSON(w, r, &req); err != nil {
			core.WriteError(w, err)
			return
		}
		req.Host = canonicalWakeHost(req.Host)
		if !validWakeClaim(req) {
			core.WriteError(w, core.Fail("validation_failed", "Supply a Codex chat target and host name using letters, digits and . _ - : only.", 400))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if err = store.ReadForWrite(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			return requireBoundWakeWorker(ctx, tx, scope)
		}); err != nil {
			core.WriteError(w, err)
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "workers.wake_location", Target: worker, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if err := requireBoundWakeWorker(ctx, tx, scope); err != nil {
				return nil, err
			}
			if err := activePrimaryWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return nil, err
			}
			current, err := readWakeLocation(ctx, tx, scope.ProjectID, worker)
			if err != nil {
				return nil, err
			}
			value := receipt{ID: worker, Revision: current.Revision, Outcome: "unchanged"}
			// Repeating the current location changes nothing, so an enrolled
			// self-claim keeps its attribution when another client repeats it.
			sameLocation := current.Kind == req.Kind && current.Host == req.Host && current.Target == req.Target
			if sameLocation && current.ClaimGeneration > 0 && current.ActorWorkerID == worker {
				return value, nil
			}
			if current.Revision == int64(^uint64(0)>>1) {
				return nil, core.Fail("revision_exhausted", "The wake location revision is exhausted.", 409)
			}
			value.Revision = current.Revision + 1
			value.Outcome = "updated"
			if sameLocation {
				// An older self-claim made before enrollment was automatic.
				_, err = tx.ExecContext(ctx, `UPDATE worker_wake_locations SET revision=?,actor_id=?,actor_worker_id=? WHERE project_id=? AND worker_id=?`, value.Revision, scope.PrincipalID, scope.WorkerID, scope.ProjectID, worker)
			} else {
				_, err = tx.ExecContext(ctx, `INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(project_id,worker_id) DO UPDATE SET revision=excluded.revision,kind=excluded.kind,host=excluded.host,target=excluded.target,actor_id=excluded.actor_id,actor_worker_id=excluded.actor_worker_id,claimed_at=excluded.claimed_at`, scope.ProjectID, worker, value.Revision, req.Kind, req.Host, req.Target, scope.PrincipalID, scope.WorkerID, timestamp())
			}
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM worker_host_wake_approvals WHERE project_id=? AND worker_id=?`, scope.ProjectID, worker); err != nil {
				return nil, err
			}
			generation, err := core.AppendEventSequence(ctx, tx, scope, "worker.host_wake_claimed", worker, value.Revision, struct{}{})
			if err != nil {
				return nil, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO worker_host_wake_claims(project_id,worker_id,generation)
                VALUES(?,?,?) ON CONFLICT(project_id,worker_id) DO UPDATE SET generation=excluded.generation`, scope.ProjectID, worker, generation)
			return value, err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, json.RawMessage(result))
	}
}

// clearWakeLocation removes a worker's claim so wakes stop going anywhere
// until the next claim. Clearing an unclaimed worker is unchanged.
func clearWakeLocation(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := store.Scope(r, "write")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		worker, ok := wakeLocationWorker(w, r)
		if !ok {
			return
		}
		if err = requireWakeSelf(worker, scope); err != nil {
			core.WriteError(w, err)
			return
		}
		var req struct{}
		if err = core.ReadJSON(w, r, &req); err != nil {
			core.WriteError(w, err)
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if err = store.ReadForWrite(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			return requireBoundWakeWorker(ctx, tx, scope)
		}); err != nil {
			core.WriteError(w, err)
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "workers.wake_location.clear", Target: worker, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if err := requireBoundWakeWorker(ctx, tx, scope); err != nil {
				return nil, err
			}
			if err := activePrimaryWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return nil, err
			}
			current, err := readWakeLocation(ctx, tx, scope.ProjectID, worker)
			if err != nil {
				return nil, err
			}
			if current.Revision == 0 {
				return receipt{ID: worker, Outcome: "unchanged"}, nil
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM worker_wake_locations WHERE project_id=? AND worker_id=?`, scope.ProjectID, worker); err != nil {
				return nil, err
			}
			return receipt{ID: worker, Revision: current.Revision, Outcome: "cleared"}, nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, json.RawMessage(result))
	}
}
