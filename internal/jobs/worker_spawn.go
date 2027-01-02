package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

const (
	launchMaxPending  = time.Hour
	launchResultGrace = 2 * time.Minute
)

func registerWorkerSpawn(mux apiroutes.Registrar, store *core.Store, config registration) {
	const project = "/api/v1/projects/{project_id}"
	apiroutes.Client(mux).HandleFunc("POST "+project+"/workers/spawn", spawnWorker(store, config))
	apiroutes.Client(mux).HandleFunc("POST "+project+"/workers/launches/{launch_id}/startup-receipt", workerStartupReceipt(store))
	host := apiroutes.Private(mux)
	host.HandleFunc("GET "+project+"/wake/launches/next", nextWorkerLaunch(store))
	host.HandleFunc("POST "+project+"/wake/launches/{launch_id}/claim", claimWorkerLaunch(store, false))
	host.HandleFunc("POST "+project+"/wake/launches/{launch_id}/claim-verified", claimWorkerLaunch(store, true))
	host.HandleFunc("POST "+project+"/wake/launches/{launch_id}/register-wake", registerFreshLaunchWake(store))
	host.HandleFunc("POST "+project+"/wake/launches/{launch_id}/claim-existing", claimExistingWorkerLaunch(store))
	host.HandleFunc("POST "+project+"/wake/launches/{launch_id}/finish", finishWorkerLaunch(store))
}

func spawnWorker(store *core.Store, config registration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The launch host selects the checkout. Its claim and finish routes
		// remain manager-only.
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "invalid_query"); err != nil {
			core.WriteError(w, err)
			return
		}
		var req workerspawn.Request
		if err := core.ReadJSONLimit(w, r, &req, workerspawn.MaxRequestBytes); err != nil {
			core.WriteError(w, err)
			return
		}
		if _, missing := req.MissingSettings(); missing != "" {
			core.WriteError(w, core.Fail("validation_failed", missing, 400))
			return
		}
		req.Host = strings.ToLower(req.Host)
		if !req.Valid() || !validRoleBrief(req.RoleBrief) {
			core.WriteError(w, core.Fail("validation_failed", "Supply a name, role brief, valid host and launch settings, and either a title and brief for a new job or an existing job ID with its current revision.", 400))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		raw, err := store.Mutate(r.Context(), scope, core.Mutation{
			Operation: "workers.spawn", Target: "workers", Key: key, Request: req,
		}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			return provisionWorkerLaunch(ctx, tx, store.InstanceID(), scope, config, req)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var result workerspawn.Receipt
		if err = json.Unmarshal(raw, &result); err == nil {
			err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
				return readWorkerLaunchResult(ctx, tx, scope.ProjectID, store.InstanceID(), &result)
			})
		}
		if err != nil {
			core.WriteError(w, core.Fail("outcome_unknown", "The launch receipt was unavailable. Replay the original request and key to recover it.", 503))
			return
		}
		core.WriteJSON(w, http.StatusOK, result)
	}
}

func provisionWorkerLaunch(ctx context.Context, tx *sql.Tx, instance string, scope core.Scope, config registration, req workerspawn.Request) (workerspawn.Receipt, error) {
	var result workerspawn.Receipt
	if scope.WorkerID != "" {
		if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, scope.WorkerID); err != nil {
			return result, err
		}
	}
	if req.JobID != "" {
		current, err := readJob(ctx, tx, scope.ProjectID, req.JobID)
		if err != nil {
			return result, err
		}
		if current.Revision != req.ExpectedRevision {
			return result, revisionConflict(current.Revision)
		}
		if current.Status != "active" {
			return result, core.Fail("job_not_active", "Only an active job can start a new worker chat.", 409)
		}
	}
	worker, err := core.InsertWorker(ctx, tx, scope, req.Name, req.WorkerType)
	if err != nil {
		return result, err
	}
	if err := storeRoleBrief(ctx, tx, scope, worker, 1, req.RoleBrief); err != nil {
		return result, err
	}
	var assigned receipt
	if req.JobID == "" {
		assigned, err = insertJob(ctx, tx, scope, createRequest{Title: req.Title, Brief: req.Brief, WorkerID: worker, Status: "active", ShowVisitors: req.ShowVisitors})
	} else {
		assigned, err = applyJobEdit(ctx, tx, scope, req.JobID, editRequest{ExpectedRevision: req.ExpectedRevision, WorkerID: &worker}, config)
	}
	if err != nil {
		return result, err
	}

	result = workerspawn.Receipt{LaunchID: core.NewID("worker_launch"), WorkerID: worker, JobID: assigned.ID, Host: req.Host, Kind: req.Kind, State: "pending"}
	launch := req.Launch(workerFirstMessage(scope, result, req))
	payload, err := json.Marshal(launch)
	if err != nil {
		return result, err
	}
	setting, err := opvars.ReadSetting(ctx, tx, scope.ProjectID, settingsmodel.WorkerLaunchDeadline)
	if err != nil {
		return result, err
	}
	deadlineSeconds, err := strconv.ParseInt(setting.Value, 10, 64)
	if err != nil {
		return result, err
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `INSERT INTO worker_launches(project_id,id,instance_id,worker_id,job_id,host,kind,state,launch_json,created_unix)
		VALUES(?,?,?,?,?,?,?,'pending',?,?)`, scope.ProjectID, result.LaunchID, instance, worker, assigned.ID, req.Host, req.Kind, string(payload), now); err != nil {
		return result, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO worker_startup_receipts(project_id,launch_id,launcher_worker_id,deadline_unix)
		VALUES(?,?,?,?)`, scope.ProjectID, result.LaunchID, scope.WorkerID, now+deadlineSeconds); err != nil {
		return result, err
	}
	return result, core.AppendEvent(ctx, tx, scope, core.WorkerLaunchQueuedEvent, result.LaunchID, 1, struct{}{})
}

func workerFirstMessage(scope core.Scope, result workerspawn.Receipt, req workerspawn.Request) string {
	// The launcher knows a Codex chat's ID before its first message. Claude Code
	// assigns the session ID itself, so that chat reads its own.
	target := fmt.Sprintf("target %q", workerspawn.ChatIDPlaceholder)
	if req.Kind == "claude" {
		target = fmt.Sprintf("as target the session ID that %s prints in your shell (run it first; never send the variable name)", workerspawn.ChatIDCommand(req.Kind))
	}
	msg := fmt.Sprintf(`You are the FireController worker %q (%s) in project %s. On every FireController MCP call, use project %q and as_worker %q. Other workers' connectors or configuration entries in this environment are not yours.

1. Run doctor and read your role brief. Claim wakes for this chat with worker_wake_location_claim. Use kind %s, host %q, and %s.
2. After claiming wakes, call worker_startup_receipt for launch %s with an explicit idempotency key.
3. Read job %s with job_read. Follow the assigned brief and record progress with job_update using the current revision and an explicit idempotency key.
4. This chat opened in the project's main checkout. If the job requires repository edits, create your own worktree from inside this checkout and make the edits there.
5. Keep going until the job's done_when is met, then complete it with its result. If one step is blocked, record it and carry on with the rest. Then report the result`, req.Name, result.WorkerID, scope.ProjectID, scope.ProjectID, result.WorkerID, req.Kind, result.Host, target, result.LaunchID, result.JobID)
	if scope.WorkerID != "" {
		msg += fmt.Sprintf(" via inbox_send to the worker who spawned you (%s).", scope.WorkerID)
	} else {
		msg += " via inbox_send to the project's coordinator (recipient coordinator)."
	}
	if req.ExtraInstructions != "" {
		msg += "\n\nAdditional instructions from the requester:\n" + req.ExtraInstructions
	}
	return msg
}

func readWorkerLaunchResult(ctx context.Context, tx *sql.Tx, project, instance string, result *workerspawn.Receipt) error {
	var origin string
	var created, claimed int64
	err := tx.QueryRowContext(ctx, `SELECT instance_id,state,reason,chat_id,created_unix,claimed_unix,started_model,started_effort
		FROM worker_launches WHERE project_id=? AND id=?`, project, result.LaunchID).
		Scan(&origin, &result.State, &result.Reason, &result.ChatID, &created, &claimed, &result.StartedModel, &result.StartedEffort)
	if err != nil {
		return err
	}
	now := time.Now()
	switch {
	case result.State == "pending" && origin != instance:
		result.State, result.Reason = "failed", "instance_changed"
	case result.State == "pending" && created <= now.Add(-launchMaxPending).Unix():
		result.State, result.Reason = "failed", "host_unavailable"
	case result.State == "claimed" && (origin != instance || claimed <= now.Add(-launchResultGrace).Unix()):
		result.State, result.Reason = "unknown", "result_unreported"
	}
	return nil
}

func nextWorkerLaunch(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		q, err := core.QueryKeys(r, "invalid_query", "host")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		host := strings.ToLower(q.Get("host"))
		if !workerspawn.Token(host, 253) {
			core.WriteError(w, core.Fail("validation_failed", "Supply one valid host.", 400))
			return
		}
		result, err := store.WaitForWorkerLaunch(r.Context(), scope, workerspawn.HostWaitSeconds*time.Second, func() (string, error) {
			var next string
			err := store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
				// A confirmed report-only setting releases new launches without
				// waiting for a helper reading. If the setting cannot be read,
				// retain the existing stored admission decision.
				setting, settingErr := opvars.ReadSetting(ctx, tx, scope.ProjectID, settingsmodel.ComputerSteps)
				reportOnly := settingErr == nil && setting.Value == settingsmodel.ReportOnly
				err := tx.QueryRowContext(ctx, `SELECT id FROM worker_launches
					WHERE project_id=?1 AND instance_id=?2 AND host=?3 AND state='pending' AND created_unix>?4
					AND (?5 OR NOT EXISTS(SELECT 1 FROM computers c WHERE c.project_id=?1 AND c.host=?3 AND c.held=1))
					ORDER BY created_unix,id LIMIT 1`, scope.ProjectID, store.InstanceID(), host, time.Now().Add(-launchMaxPending).Unix(), reportOnly).Scan(&next)
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				return err
			})
			return next, err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, struct {
			LaunchID string `json:"launch_id"`
		}{result})
	}
}

func claimWorkerLaunch(store *core.Store, verified bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Host string `json:"host"`
		}
		scope, id, key, err := workerLaunchRequest(w, r, store, &req)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		req.Host = strings.ToLower(req.Host)
		if !workerspawn.Token(req.Host, 253) {
			core.WriteError(w, core.Fail("validation_failed", "Supply one valid host.", 400))
			return
		}
		operation := "worker.launch.claim"
		if verified {
			operation = "worker.launch.claim.verified"
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{
			Operation: operation, Target: id, Key: key, Request: req,
		}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			return takeWorkerLaunch(ctx, tx, scope.ProjectID, store.InstanceID(), id, req.Host, key, verified)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, result)
	}
}

func takeWorkerLaunch(ctx context.Context, tx *sql.Tx, project, instance, id, host, key string, verified bool) (workerspawn.Claim, error) {
	var payload string
	var assignment workerspawn.Assignment
	var eligible bool
	now := time.Now()
	where := ` WHERE project_id=? AND instance_id=? AND id=? AND host=? AND state='pending' AND created_unix>?`
	args := []any{project, instance, id, host, now.Add(-launchMaxPending).Unix()}
	err := tx.QueryRowContext(ctx, `SELECT launch_json,worker_id,job_id,COALESCE((SELECT j.revision FROM jobs j WHERE
        j.project_id=worker_launches.project_id AND j.id=worker_launches.job_id),0), EXISTS(
		SELECT 1 FROM jobs j JOIN workers w ON w.project_id=j.project_id AND w.id=j.worker_id
		WHERE j.project_id=worker_launches.project_id AND j.id=worker_launches.job_id AND w.id=worker_launches.worker_id AND j.status='active'
		AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM worker_pause_state p WHERE p.project_id=w.project_id AND p.worker_id=w.id AND p.paused<>0)
	) FROM worker_launches`+where, args...).Scan(&payload, &assignment.WorkerID, &assignment.JobID, &assignment.Revision, &eligible)
	if errors.Is(err, sql.ErrNoRows) {
		return workerspawn.Claim{}, nil
	}
	if err != nil {
		return workerspawn.Claim{}, err
	}
	if !eligible {
		_, err = tx.ExecContext(ctx, `UPDATE worker_launches SET state='failed',reason='worker_or_job_unavailable',launch_json=''`+where, args...)
		return workerspawn.Claim{}, err
	}
	var launch workerspawn.Launch
	if err = json.Unmarshal([]byte(payload), &launch); err != nil || !launch.Valid() || !assignment.Valid() || launch.Host != host {
		return workerspawn.Claim{}, core.Fail("storage_unavailable", "The stored worker launch is unavailable.", 500)
	}
	verifiedPayload := ""
	if verified {
		value, err := json.Marshal(map[string]int64{"verified_job_revision": assignment.Revision})
		if err != nil {
			return workerspawn.Claim{}, err
		}
		verifiedPayload = string(value)
	}
	_, err = tx.ExecContext(ctx, `UPDATE worker_launches SET state='claimed',claim_key=?,claimed_unix=?,launch_json=?`+where, append([]any{key, now.Unix(), verifiedPayload}, args...)...)
	result := workerspawn.Claim{Launch: &launch}
	if verified {
		result.Assignment = &assignment
	}
	return result, err
}

func finishWorkerLaunch(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req workerspawn.Finish
		scope, id, key, err := workerLaunchRequest(w, r, store, &req)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		req.Host = strings.ToLower(req.Host)
		if !req.Valid() {
			core.WriteError(w, core.Fail("validation_failed", "Supply the claiming host, key and a valid launch result.", 400))
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{
			Operation: "worker.launch.finish", Target: id, Key: key, Request: req,
		}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			state := "started"
			switch req.Reason {
			case "directory_unavailable", workerspawn.ProjectCheckoutMissing, workerspawn.SettingsMismatch:
				state = "failed"
			case "launch_unconfirmed":
				state = "unknown"
			}
			if state == "started" {
				// Verified launches may have received a runtime acknowledgement
				// after the assignment changed. Do not enable delivery for them.
				var valid bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_launches l WHERE l.project_id=? AND l.instance_id=? AND l.id=? AND l.host=? AND l.claim_key=? AND l.state='claimed'
               AND (l.launch_json='' OR (json_valid(l.launch_json) AND l.chat_id=? AND EXISTS(
                 SELECT 1 FROM jobs j JOIN worker_wake_locations c ON c.project_id=j.project_id AND c.worker_id=j.worker_id AND c.target=l.chat_id AND c.kind=l.kind AND lower(c.host)=l.host
                 WHERE j.project_id=l.project_id AND j.id=l.job_id AND j.worker_id=l.worker_id AND j.status='active'
                 AND j.revision=json_extract(l.launch_json,'$.verified_job_revision')
                 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=l.project_id AND r.worker_id=l.worker_id)
                 AND NOT EXISTS(SELECT 1 FROM worker_pause_state p WHERE p.project_id=l.project_id AND p.worker_id=l.worker_id AND p.paused<>0)
               ))))`, scope.ProjectID, store.InstanceID(), id, req.Host, req.Claim, req.ChatID).Scan(&valid); err != nil {
					return nil, err
				}
				if !valid {
					return nil, core.Fail("launch_claim_unavailable", "The current assignment or registered target changed before acknowledgement.", 409)
				}
			}
			res, err := tx.ExecContext(ctx, `UPDATE worker_launches SET state=?,reason=?,chat_id=?,started_model=?,started_effort=?
				WHERE project_id=? AND instance_id=? AND id=? AND host=? AND claim_key=? AND state='claimed' AND (chat_id='' OR chat_id=?)`,
				state, req.Reason, req.ChatID, req.StartedModel, req.StartedEffort, scope.ProjectID, store.InstanceID(), id, req.Host, req.Claim, req.ChatID)
			if err != nil {
				return nil, err
			}
			count, err := res.RowsAffected()
			if err != nil {
				return nil, err
			}
			if count != 1 {
				return nil, core.Fail("launch_claim_unavailable", "The claiming host and key no longer hold this launch.", 409)
			}
			return struct{}{}, nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, result)
	}
}

func workerLaunchRequest(w http.ResponseWriter, r *http.Request, store *core.Store, dst any) (core.Scope, string, string, error) {
	scope, err := apiroutes.Authorize(store, r)
	if err != nil {
		return scope, "", "", err
	}
	id := r.PathValue("launch_id")
	if !workerspawn.Token(id, 128) {
		return scope, "", "", core.Fail("validation_failed", "Supply a valid launch ID.", 400)
	}
	if _, err := core.QueryKeys(r, "invalid_query"); err != nil {
		return scope, "", "", err
	}
	if err := core.ReadJSONLimit(w, r, dst, 2<<10); err != nil {
		return scope, "", "", err
	}
	key, err := core.IdempotencyKey(r, "idempotency_key_required")
	if err == nil && !workerspawn.Token(key, 128) {
		err = core.Fail("validation_failed", "Supply a valid host operation key.", 400)
	}
	return scope, id, key, err
}
