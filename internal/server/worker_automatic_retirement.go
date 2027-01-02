package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

const automaticRetirementActor = "service-temporary-worker-retirement"
const automaticRetirementReason = "temporary_worker_idle"

// These conditions are shared by discovery and the write transaction. The
// single writer also serializes assignments, role changes and manual restores.
const eligibleTemporaryWorker = `p.worker_type='temporary'
 AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.project_id)
 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=p.project_id AND r.worker_id=p.worker_id)
 AND NOT EXISTS(SELECT 1 FROM worker_pause_state s WHERE s.project_id=p.project_id AND s.worker_id=p.worker_id AND s.paused=1)
 AND NOT EXISTS(SELECT 1 FROM project_roles r WHERE r.project_id=p.project_id AND r.worker_id=p.worker_id)
 AND NOT EXISTS(SELECT 1 FROM jobs j WHERE j.project_id=p.project_id AND j.worker_id=p.worker_id AND j.status<>'completed')
 AND (NOT EXISTS(SELECT 1 FROM instance_operators o WHERE o.project_id=p.project_id AND o.worker_id=p.worker_id)
 OR EXISTS(SELECT 1 FROM instance_operators o WHERE (o.project_id<>p.project_id OR o.worker_id<>p.worker_id)
 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=o.project_id AND r.worker_id=o.worker_id)))`

// A removed claim or an unconfirmed launch does not prove that there is no chat.
const noWorkerChat = `p.had_chat=0
 AND NOT EXISTS(SELECT 1 FROM worker_wake_locations l WHERE l.project_id=p.project_id AND l.worker_id=p.worker_id)
 AND NOT EXISTS(SELECT 1 FROM worker_launches l WHERE l.project_id=p.project_id AND l.worker_id=p.worker_id
 AND NOT (l.state='failed' AND l.chat_id='' AND l.reason IN ('worker_or_job_unavailable','directory_unavailable','` + workerspawn.ProjectCheckoutMissing + `')))`

type retirementClaim struct {
	Host       string `json:"host"`
	Target     string `json:"target"`
	Generation int64  `json:"generation"`
}

type temporaryCandidate struct {
	WorkerID string `json:"worker_id"`
	retirementClaim
}

// A host registers a chat before sending its first prompt. Until both
// launch and startup are confirmed, even an empty turn list is ambiguous.
const retirementClaimJoin = ` JOIN worker_wake_locations l ON l.project_id=p.project_id AND l.worker_id=p.worker_id
 JOIN worker_host_wake_claims h ON h.project_id=p.project_id AND h.worker_id=p.worker_id
 LEFT JOIN worker_launches launch ON launch.project_id=p.project_id AND launch.worker_id=p.worker_id `

const confirmedRetirementChat = `l.kind='codex' AND l.host=? COLLATE NOCASE
 AND ((launch.id IS NULL AND l.actor_worker_id=p.worker_id)
 OR (launch.state='started' AND (l.actor_worker_id=p.worker_id OR
 (launch.kind=l.kind AND launch.host=lower(l.host) AND launch.chat_id=l.target
 AND launch.instance_id=(SELECT value FROM metadata WHERE key='instance_id')))
 AND EXISTS(SELECT 1 FROM worker_startup_receipts s WHERE s.project_id=p.project_id
 AND s.launch_id=launch.id AND s.received_unix>0)))`

func retirementCutoff(ctx context.Context, tx *sql.Tx, project string, now time.Time) (int64, error) {
	setting, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.WorkerRetirementIdle)
	if err != nil {
		return 0, err
	}
	seconds, err := strconv.ParseInt(setting.Value, 10, 64)
	return now.Unix() - seconds, err
}

func (a *api) temporaryWorkerCandidates(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	query, err := core.QueryKeys(r, "validation_failed", "host", "cursor")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	host := query.Get("host")
	if !workerspawn.Token(host, 253) {
		core.WriteError(w, core.Fail("validation_failed", "Supply the wake host.", 400))
		return
	}
	cursorKind := "temporary-retirement:" + host
	after, err := a.store.ParseCursor(scope, cursorKind, query.Get("cursor"))
	if err != nil {
		core.WriteError(w, err)
		return
	}
	const limit = 50
	items := make([]temporaryCandidate, 0, limit+1)
	err = a.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		cutoff, err := retirementCutoff(ctx, tx, scope.ProjectID, time.Now())
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT p.worker_id,l.host,l.target,h.generation FROM worker_lifecycles p`+retirementClaimJoin+
			`WHERE p.project_id=? AND p.worker_id>? AND p.idle_since<=? AND `+confirmedRetirementChat+` AND `+eligibleTemporaryWorker+
			` ORDER BY p.worker_id LIMIT ?`, scope.ProjectID, after, cutoff, host, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item temporaryCandidate
			if err := rows.Scan(&item.WorkerID, &item.Host, &item.Target, &item.Generation); err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	cursor := ""
	if len(items) > limit {
		items = items[:limit]
		cursor = a.store.Cursor(scope, cursorKind, items[len(items)-1].WorkerID)
	}
	core.WriteJSON(w, 200, map[string]any{"items": items, "has_more": cursor != "", "cursor": cursor})
}

func (a *api) retireIdleWorkerOnHost(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var claim retirementClaim
	if err := core.ReadJSON(w, r, &claim); err != nil {
		core.WriteError(w, err)
		return
	}
	if !workerspawn.Token(claim.Host, 253) || !workerspawn.ValidChatID(claim.Target) || claim.Generation <= 0 {
		core.WriteError(w, core.Fail("validation_failed", "Supply the exact observed Codex host, chat and claim generation.", 400))
		return
	}
	key, err := key(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	worker := r.PathValue("worker_id")
	raw, err := a.store.Mutate(r.Context(), scope, core.Mutation{Operation: "workers.retire_automatic", Target: worker, Key: key, Request: claim}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		retired, err := tryAutomaticRetirement(ctx, tx, scope.ProjectID, worker, &claim, time.Now())
		return map[string]bool{"retired": retired}, err
	})
	complete(w, raw, err)
}

func tryAutomaticRetirement(ctx context.Context, tx *sql.Tx, project, worker string, claim *retirementClaim, now time.Time) (bool, error) {
	cutoff, err := retirementCutoff(ctx, tx, project, now)
	if err != nil {
		return false, err
	}
	join, condition := "", noWorkerChat
	args := []any{project, worker, cutoff}
	if claim != nil {
		join, condition = retirementClaimJoin, confirmedRetirementChat+` AND l.target=? AND h.generation=?`
		args = append(args, claim.Host, claim.Target, claim.Generation)
	}
	var starter string
	err = tx.QueryRowContext(ctx, `SELECT coalesce(nullif(p.started_by,''),(
 SELECT nullif(s.launcher_worker_id,'') FROM worker_launches l JOIN worker_startup_receipts s
 ON s.project_id=l.project_id AND s.launch_id=l.id WHERE l.project_id=p.project_id AND l.worker_id=p.worker_id),'')
 FROM worker_lifecycles p `+join+` WHERE p.project_id=? AND p.worker_id=? AND p.idle_since<=? AND `+
		condition+` AND `+eligibleTemporaryWorker, args...).Scan(&starter)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	scope := core.Scope{ProjectID: project, PrincipalID: automaticRetirementActor}
	destination, err := automaticForwardingDestination(ctx, tx, project, worker, starter)
	if err != nil {
		return false, err
	}
	if destination == "" {
		notes, err := retirementItems(tx.QueryContext(ctx, workerRetirementPendingNotes+` LIMIT 1`, project, worker, project, worker))
		if err != nil {
			return false, err
		}
		messages, err := retirementItems(inbox.RetirementPendingMessages(ctx, tx, project, worker))
		if err != nil || notes.Count+messages.Count > 0 {
			return false, err
		}
	} else {
		if err := reassignRetirementNotes(ctx, tx, scope, worker, destination, now); err != nil {
			return false, err
		}
		if err := inbox.ForwardAutomaticRetirement(ctx, tx, scope, worker, destination); err != nil {
			return false, err
		}
	}
	err = retireWorkerRecord(ctx, tx, scope, worker, automaticRetirementReason, now)
	return err == nil, err
}

func automaticForwardingDestination(ctx context.Context, tx *sql.Tx, project, worker, starter string) (string, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workers w WHERE w.project_id=? AND w.id=? AND w.id<>?
 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id))`, project, starter, worker).Scan(&active)
	if err != nil || active {
		return starter, err
	}
	return inbox.RoleHolder(ctx, tx, project, inbox.RoleCoordinator)
}

func reassignRetirementNotes(ctx context.Context, tx *sql.Tx, scope core.Scope, worker, recipient string, now time.Time) error {
	rows, err := tx.QueryContext(ctx, workerRetirementPendingNotes, scope.ProjectID, worker, scope.ProjectID, worker)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		var count int
		if err = rows.Scan(&id, &count); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if err := errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return err
	}
	stamp := now.UTC().Format("2006-01-02T15:04:05.000000000Z")
	for _, id := range ids {
		var revision int64
		// The previous revision keeps the original job reference. A pending
		// note cannot keep a live link to a job assigned to a retired worker.
		if err := tx.QueryRowContext(ctx, `UPDATE notes SET worker_id=?, revision=revision+1, updated_at=?,
 job_id=CASE WHEN EXISTS(SELECT 1 FROM jobs j WHERE j.project_id=notes.project_id AND j.id=notes.job_id AND j.worker_id=?) THEN NULL ELSE job_id END
 WHERE project_id=? AND id=? RETURNING revision`, recipient, stamp, worker, scope.ProjectID, id).Scan(&revision); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO note_revisions(project_id,note_id,revision,worker_id,job_id,phase,kind,body,status,status_reason,created_at,updated_at,actor_id,actor_worker_id,recorded_at)
 SELECT project_id,id,revision,worker_id,job_id,phase,kind,body,status,status_reason,created_at,updated_at,?,'',updated_at
 FROM notes WHERE project_id=? AND id=?`, scope.PrincipalID, scope.ProjectID, id); err != nil {
			return err
		}
		if err := core.AppendEvent(ctx, tx, scope, "note.updated", id, revision, map[string]string{"note_id": id}); err != nil {
			return err
		}
	}
	return nil
}
