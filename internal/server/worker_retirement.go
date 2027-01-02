package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

type workerRetirementItems struct {
	Count int64    `json:"count"`
	IDs   []string `json:"ids"`
}
type workerRetirementBlockers struct {
	Jobs  workerRetirementItems `json:"jobs"`
	Notes workerRetirementItems `json:"notes"`
}
type workerRetirementStatus struct {
	WorkerID          string                   `json:"worker_id"`
	Retired           bool                     `json:"retired"`
	Automatic         bool                     `json:"automatic,omitempty"`
	CanRetire         bool                     `json:"can_retire"`
	Blockers          workerRetirementBlockers `json:"blockers"`
	MessagesToForward workerRetirementItems    `json:"messages_to_forward"`
}

// Drive each arm from the target worker's own index range. The jobs-first
// CROSS JOIN keeps the second arm from scanning a project's unrelated notes.
// UNION counts a note that matches both its direct and job target only once.
// Mistakes log entries are the coordinator's to close, so they never block.
const workerRetirementPendingNotes = `SELECT id,count(*) OVER() FROM (
 SELECT n.id FROM notes AS n INDEXED BY notes_project_worker_created
 WHERE n.project_id=? AND n.worker_id=? AND n.status='pending' AND n.phase<>'` + inbox.NoteFriction + `'
 UNION
 SELECT n.id FROM jobs AS j INDEXED BY jobs_project_worker_order
 CROSS JOIN notes AS n INDEXED BY notes_project_job_created
 ON n.project_id=j.project_id AND n.job_id=j.id
 WHERE j.project_id=? AND j.worker_id=? AND n.status='pending' AND n.phase<>'` + inbox.NoteFriction + `'
)`

func retirementItems(rows *sql.Rows, err error) (workerRetirementItems, error) {
	items := workerRetirementItems{IDs: []string{}}
	if err != nil {
		return items, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &items.Count); err != nil {
			return items, err
		}
		items.IDs = append(items.IDs, id)
	}
	return items, rows.Err()
}

func readWorkerRetirement(ctx context.Context, tx *sql.Tx, project, worker string) (workerRetirementStatus, error) {
	status := workerRetirementStatus{WorkerID: worker}
	if err := core.CheckWorker(ctx, tx, project, worker); err != nil {
		return status, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_retirements WHERE project_id=?1 AND worker_id=?2),
 EXISTS(SELECT 1 FROM worker_retirements WHERE project_id=?1 AND worker_id=?2 AND actor_id=?3)`, project, worker, automaticRetirementActor).Scan(&status.Retired, &status.Automatic); err != nil {
		return status, err
	}
	var err error
	status.Blockers.Jobs, err = retirementItems(tx.QueryContext(ctx, `SELECT id,count(*) OVER() FROM jobs WHERE project_id=? AND worker_id=? AND status<>'completed' ORDER BY id LIMIT 20`, project, worker))
	if err != nil {
		return status, err
	}
	status.Blockers.Notes, err = retirementItems(tx.QueryContext(ctx, workerRetirementPendingNotes+` ORDER BY id LIMIT 20`, project, worker, project, worker))
	if err != nil {
		return status, err
	}
	status.CanRetire = !status.Retired && status.Blockers.Jobs.Count == 0 && status.Blockers.Notes.Count == 0
	return status, nil
}

func (a *api) workerRetirement(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var status workerRetirementStatus
	err = a.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		status, err = readWorkerRetirement(ctx, tx, scope.ProjectID, r.PathValue("worker_id"))
		if err != nil {
			return err
		}
		status.MessagesToForward, err = retirementItems(inbox.RetirementPendingMessages(ctx, tx, scope.ProjectID, status.WorkerID))
		return err
	})
	if !readsWorkerLifecycle(r) {
		status.Automatic = false
	}
	complete(w, status, err)
}

func (a *api) retireWorker(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var request struct{}
	if err := core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	k, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	id := r.PathValue("worker_id")
	result, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "workers.retire", Target: id, Key: k, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		status, err := readWorkerRetirement(ctx, tx, scope.ProjectID, id)
		if err != nil {
			return nil, err
		}
		outcome := "unchanged"
		if !status.Retired {
			if !status.CanRetire {
				return nil, &core.Error{Code: "worker_retirement_blocked", Message: "Finish or reassign the listed jobs and resolve or reassign the listed notes before retiring this worker.", Status: 409, Details: status.Blockers}
			}
			lastOperator, err := isLastOperator(ctx, tx, scope.ProjectID, id)
			if err != nil {
				return nil, err
			}
			if lastOperator {
				return nil, core.Fail("last_operator", "This worker is the only one that receives instance health alerts. Set another operator (settings.health.operators) before retiring it.", 409)
			}
			if err := inbox.ForwardOnRetirement(ctx, tx, scope, id); err != nil {
				return nil, err
			}
			if err := retireWorkerRecord(ctx, tx, scope, id, "", time.Now()); err != nil {
				return nil, err
			}
			// Roles the worker held become vacant; tell the coordinator, or operations.
			if err := inbox.NotifyRolesVacated(ctx, tx, scope, id); err != nil {
				return nil, err
			}
			outcome = "retired"
		}
		return map[string]any{"id": id, "revision": 2, "outcome": outcome}, nil
	})
	complete(w, result, err)
}

const lastOperatorSQL = `EXISTS(SELECT 1 FROM instance_operators WHERE project_id=? AND worker_id=?)
 AND NOT EXISTS(SELECT 1 FROM instance_operators o WHERE NOT (o.project_id=? AND o.worker_id=?)
  AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=o.project_id AND r.worker_id=o.worker_id))`

func isLastOperator(ctx context.Context, tx *sql.Tx, project, worker string) (bool, error) {
	var last bool
	err := tx.QueryRowContext(ctx, "SELECT "+lastOperatorSQL, project, worker, project, worker).Scan(&last)
	return last, err
}

func retireWorkerRecord(ctx context.Context, tx *sql.Tx, scope core.Scope, worker, reason string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO worker_retirements(project_id,worker_id,retired_at,actor_id) VALUES(?,?,?,?)`, scope.ProjectID, worker, now.UTC().Format(time.RFC3339Nano), scope.PrincipalID); err != nil {
		return err
	}
	return recordWorkerLifecycle(ctx, tx, scope, worker, "retired", 2, reason)
}

func recordWorkerLifecycle(ctx context.Context, tx *sql.Tx, scope core.Scope, worker, transition string, revision int64, automaticReason string) error {
	data := map[string]string{"worker_id": worker}
	if automaticReason != "" {
		data["mode"] = "automatic"
		data["reason"] = automaticReason
	}
	if err := core.AppendEvent(ctx, tx, scope, "workers."+transition, worker, revision, data); err != nil || automaticReason != "" {
		return err
	}
	var name, kind, target string
	var hostWake bool
	var sequence int64
	// The event just appended identifies this transition, even when the same
	// worker completes multiple retire and restore cycles.
	err := tx.QueryRowContext(ctx, `SELECT w.name,l.kind,l.target,
 (SELECT max(sequence) FROM events WHERE project_id=w.project_id),
 EXISTS(SELECT 1 FROM worker_host_wake_claims h WHERE h.project_id=l.project_id AND h.worker_id=l.worker_id)
 FROM worker_wake_locations l JOIN workers w ON w.project_id=l.project_id AND w.id=l.worker_id
 WHERE l.project_id=? AND l.worker_id=?`, scope.ProjectID, worker).Scan(&name, &kind, &target, &sequence, &hostWake)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if core.WakeHelperManagesChatArchive(kind, hostWake) {
		return nil
	}
	coordinator, err := inbox.RoleHolder(ctx, tx, scope.ProjectID, inbox.RoleCoordinator)
	if err != nil || coordinator == "" || coordinator == worker {
		return err
	}
	body := fmt.Sprintf("Worker retired: %s (%s). Its chat (%s, %s) is no longer needed; archive it if your client allows.", name, worker, kind, target)
	if transition == "restored" {
		body = fmt.Sprintf("Worker restored: %s (%s). Its chat (%s, %s) is needed again; restore it if your client allows.", name, worker, kind, target)
	}
	_, err = inbox.PublishControllerMessage(ctx, tx, scope, fmt.Sprintf("worker-chat-lifecycle:%d", sequence), coordinator, body)
	return err
}
