package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

// wakeLaunchReceipt retains the actual generation of this fresh binding. Its
// public projection is negotiated so old strict clients remain compatible.
type wakeLaunchReceipt struct {
	wakeLocation
	ClaimGeneration int64 `json:"claim_generation,omitempty"`
}

// bindFreshLaunchWake is intentionally not the general worker wake claim. Its
// caller must already hold the authorized native host launch claim. The helper
// cannot displace an existing destination or enroll an unrelated chat.
func bindFreshLaunchWake(ctx context.Context, tx *sql.Tx, scope core.Scope, instance, launchID, host, claimKey, chatID string, expectedJobRevision int64) (wakeLaunchReceipt, error) {
	var loc wakeLaunchReceipt
	if !wakeToken(chatID, 128) || expectedJobRevision <= 0 {
		return loc, core.Fail("validation_failed", "Supply an exact chat and active job revision.", http.StatusBadRequest)
	}
	var kind, jobID string
	err := tx.QueryRowContext(ctx, `SELECT l.worker_id,l.job_id,l.kind,l.host FROM worker_launches l
 JOIN jobs j ON j.project_id=l.project_id AND j.id=l.job_id AND j.worker_id=l.worker_id
 WHERE l.project_id=? AND l.instance_id=? AND l.id=? AND l.host=? AND l.claim_key=?
 AND l.state='claimed' AND l.chat_id='' AND l.claimed_unix>? AND j.status='active' AND j.revision=?
    AND CASE WHEN json_valid(l.launch_json) THEN json_extract(l.launch_json,'$.verified_job_revision')=j.revision ELSE 0 END
    AND EXISTS(SELECT 1 FROM receipts c WHERE c.instance_id=l.instance_id AND c.project_id=l.project_id
        AND c.principal_id=? AND c.operation='worker.launch.claim.verified' AND c.target=l.id AND c.key=l.claim_key)
 AND NOT EXISTS(SELECT 1 FROM worker_pause_state p WHERE p.project_id=l.project_id AND p.worker_id=l.worker_id AND p.paused<>0)
 AND NOT EXISTS(SELECT 1 FROM worker_wake_locations w WHERE w.project_id=l.project_id
     AND (w.worker_id=l.worker_id OR (w.kind=l.kind AND lower(w.host)=l.host AND w.target=?)))`,
		scope.ProjectID, instance, launchID, host, claimKey, time.Now().Add(-launchResultGrace).Unix(), expectedJobRevision, scope.PrincipalID, chatID).
		Scan(&loc.WorkerID, &jobID, &kind, &loc.Host)
	if errors.Is(err, sql.ErrNoRows) {
		return loc, core.Fail("launch_claim_unavailable", "The exact fresh launch or assignment no longer matches.", http.StatusConflict)
	}
	if err != nil {
		return loc, err
	}
	if err := activePrimaryWorker(ctx, tx, scope.ProjectID, loc.WorkerID); err != nil {
		return loc, err
	}
	loc.Kind, loc.Target, loc.Revision, loc.ClaimedAt = kind, chatID, 1, timestamp()
	loc.HostWake = true
	if _, err := tx.ExecContext(ctx, `INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at)
 VALUES(?,?,?,?,?,?,?,?,?)`, scope.ProjectID, loc.WorkerID, loc.Revision, kind, loc.Host, chatID, scope.PrincipalID, scope.WorkerID, loc.ClaimedAt); err != nil {
		return loc, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE worker_launches SET chat_id=? WHERE project_id=? AND id=?`, chatID, scope.ProjectID, launchID); err != nil {
		return loc, err
	}
	if err := core.AppendEvent(ctx, tx, scope, "worker.wake_location_changed", loc.WorkerID, loc.Revision, struct{}{}); err != nil {
		return loc, err
	}
	if err := core.AppendEvent(ctx, tx, scope, "worker.host_wake_claimed", loc.WorkerID, loc.Revision, struct{}{}); err != nil {
		return loc, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO worker_host_wake_claims(project_id,worker_id,generation)
 SELECT ?,?,max(sequence) FROM events WHERE project_id=? RETURNING generation`, scope.ProjectID, loc.WorkerID, scope.ProjectID).Scan(&loc.ClaimGeneration)
	return loc, err
}

func registerFreshLaunchWake(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req workerspawn.WakeRegistration
		scope, id, key, err := workerLaunchRequest(w, r, store, &req)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		req.Host = strings.ToLower(req.Host)
		if !req.Valid() {
			core.WriteError(w, core.Fail("validation_failed", "Supply the claiming host, key, chat, and assigned revision.", 400))
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "worker.launch.register_wake", Target: id, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			return bindFreshLaunchWake(ctx, tx, scope, store.InstanceID(), id, req.Host, req.Claim, req.ChatID, req.ExpectedJobRevision)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		// Exact replay can recover a lost response, but cannot authorize a stale
		// assignment to receive the first message. Check the retained binding again.
		var ok bool
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_launches l
   JOIN jobs j ON j.project_id=l.project_id AND j.id=l.job_id AND j.worker_id=l.worker_id
   JOIN worker_wake_locations w ON w.project_id=l.project_id AND w.worker_id=l.worker_id AND w.kind=l.kind AND lower(w.host)=l.host AND w.target=l.chat_id
   WHERE l.project_id=? AND l.instance_id=? AND l.id=? AND l.host=? AND l.claim_key=? AND l.chat_id=?
   AND l.state='claimed' AND l.claimed_unix>? AND j.status='active' AND j.revision=?
   AND CASE WHEN json_valid(l.launch_json) THEN json_extract(l.launch_json,'$.verified_job_revision')=j.revision ELSE 0 END
   AND EXISTS(SELECT 1 FROM receipts c WHERE c.instance_id=l.instance_id AND c.project_id=l.project_id
       AND c.principal_id=? AND c.operation='worker.launch.claim.verified' AND c.target=l.id AND c.key=l.claim_key)
   AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=l.project_id AND r.worker_id=l.worker_id)
   AND NOT EXISTS(SELECT 1 FROM worker_pause_state p WHERE p.project_id=l.project_id AND p.worker_id=l.worker_id AND p.paused<>0))`,
				scope.ProjectID, store.InstanceID(), id, req.Host, req.Claim, req.ChatID, time.Now().Add(-launchResultGrace).Unix(), req.ExpectedJobRevision, scope.PrincipalID).Scan(&ok)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if !ok {
			core.WriteError(w, core.Fail("launch_claim_unavailable", "The exact registered launch or assignment no longer matches.", 409))
			return
		}
		if r.Header.Get(workerspawn.WakeClaimGenerationHeader) == "1" {
			// A historical receipt may omit the generation. Do not infer it from
			// mutable current state or alter the exact retained reply.
			core.WriteJSON(w, 200, json.RawMessage(result))
			return
		}
		// Old clients reject unknown JSON fields. Project even a replay of a
		// new receipt onto their exact original response shape.
		var legacy wakeLocation
		if err := json.Unmarshal(result, &legacy); err != nil {
			core.WriteError(w, core.Fail("storage_unavailable", "Stored wake registration receipt is unavailable.", http.StatusInternalServerError))
			return
		}
		core.WriteJSON(w, 200, legacy)
	}
}

// claimExistingWorkerLaunch creates a claimed-only manual launch for one active
// existing assignment. It never creates a worker, changes assignment, or queues
// a launch for the automatic helper.
func claimExistingWorkerLaunch(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req workerspawn.ExistingLaunch
		scope, id, key, err := workerLaunchRequest(w, r, store, &req)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		req.Host = strings.ToLower(req.Host)
		if !req.Valid() || !strings.HasPrefix(id, "worker_launch_") || len(id) < len("worker_launch_")+16 {
			core.WriteError(w, core.Fail("validation_failed", "Supply a fresh launch ID and exact existing worker, job and revision.", 400))
			return
		}
		raw, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "worker.launch.claim.verified", Target: id, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			a := req.Assignment
			if err := activePrimaryWorker(ctx, tx, scope.ProjectID, a.WorkerID); err != nil {
				return nil, err
			}
			// The ledger keeps one launch per worker, including terminal
			// outcomes and launches from before a restore.
			var previous workerspawn.Receipt
			err := tx.QueryRowContext(ctx, "SELECT id FROM worker_launches WHERE project_id=? AND worker_id=?", scope.ProjectID, a.WorkerID).Scan(&previous.LaunchID)
			if err == nil {
				if err := readWorkerLaunchResult(ctx, tx, scope.ProjectID, store.InstanceID(), &previous); err != nil {
					return nil, err
				}
				return nil, core.Fail("launch_claim_unavailable", previousLaunchMessage(previous.State), http.StatusConflict)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			now := time.Now()
			var eligible bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs j WHERE j.project_id=? AND j.id=? AND j.worker_id=?
      AND j.status='active' AND j.revision=?
      AND NOT EXISTS(SELECT 1 FROM worker_pause_state p WHERE p.project_id=j.project_id AND p.worker_id=j.worker_id AND p.paused<>0)
      AND NOT EXISTS(SELECT 1 FROM worker_wake_locations w WHERE w.project_id=j.project_id AND w.worker_id=j.worker_id)
      AND NOT EXISTS(SELECT 1 FROM worker_launches l WHERE l.project_id=j.project_id AND l.id=?))`, scope.ProjectID, a.JobID, a.WorkerID, a.Revision, id).Scan(&eligible)
			if err != nil {
				return nil, err
			}
			if !eligible {
				return nil, core.Fail("launch_claim_unavailable", "The active assignment is stale or already has a launch or wake target.", 409)
			}
			payload, err := json.Marshal(map[string]int64{"verified_job_revision": a.Revision})
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO worker_launches(project_id,id,instance_id,worker_id,job_id,host,kind,state,launch_json,created_unix,claim_key,claimed_unix)
      VALUES(?,?,?,?,?,?,'codex','claimed',?,?,?,?)`, scope.ProjectID, id, store.InstanceID(), a.WorkerID, a.JobID, req.Host, string(payload), now.Unix(), key, now.Unix()); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO worker_startup_receipts(project_id,launch_id,launcher_worker_id,deadline_unix) VALUES(?,?,?,?)`, scope.ProjectID, id, scope.WorkerID, now.Add(launchResultGrace).Unix()); err != nil {
				return nil, err
			}
			return a, nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, json.RawMessage(raw))
	}
}

func previousLaunchMessage(state string) string {
	const once = "This worker already had its one launch attempt. "
	switch state {
	case "pending", "claimed":
		return once + "It is still in progress. Wait for its result."
	case "started":
		return once + "Its chat started. Resume that chat or give the job to a new worker."
	case "failed":
		return once + "It failed. Check the launch result and give the job to a new worker."
	default:
		return once + "The outcome is unknown. Check the host for a running chat before reassigning the job."
	}
}
