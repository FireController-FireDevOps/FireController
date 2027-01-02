package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/workerview"
)

// One statement for the roster, including the group filter before pagination.
// Job clocks and waits follow jobs.readJobWork. Both note arms include completed
// jobs, and UNION counts a note addressed to both the worker and its job once.
var managementSQL = presentation.WorkerOrderCTE + `,
 work AS MATERIALIZED (
 SELECT j.id,j.worker_id,j.status,
 ((j.status='active' AND ?3<` + jobblocker.HoldUntilSQL + `) OR ` + jobblocker.StandingWaitSQL + ` OR (j.status<>'parked' AND ` + jobblocker.LiveWaitSQL + `)) AS waiting,
 (?3 >= ` + jobblocker.QuietSinceSQL + ` + ` + jobblocker.QuietDelaySQL + ` + coalesce(nullif(c.quiet_timeout_seconds,0),?4)) AS quiet
 FROM jobs j LEFT JOIN job_wait_clocks c ON c.project_id=j.project_id AND c.job_id=j.id
 WHERE j.project_id=?2 AND j.status<>'completed'
 ),
 counts AS (
 SELECT worker_id,sum(status='active') active,sum(status='blocked') blocked,sum(status='parked') parked,
 sum(status='active' AND NOT waiting AND quiet) quiet,
 sum(status='active' AND NOT waiting) runnable,sum(waiting) waiting
 FROM work GROUP BY worker_id
 ),
 notes_due AS MATERIALIZED (
 SELECT worker_id,id FROM notes WHERE project_id=?2 AND status='pending' AND phase<>'` + inbox.NoteFriction + `'
 UNION
 SELECT j.worker_id,n.id FROM notes n JOIN jobs j ON j.project_id=n.project_id AND j.id=n.job_id
 WHERE n.project_id=?2 AND n.status='pending' AND n.phase<>'` + inbox.NoteFriction + `'
 ),
 operators AS (
 SELECT o.project_id,o.worker_id FROM instance_operators o WHERE NOT EXISTS
 (SELECT 1 FROM worker_retirements r WHERE r.project_id=o.project_id AND r.worker_id=o.worker_id)
 ),
 roster AS MATERIALIZED (
 SELECT w.*,` + workerTypeSQL + ` worker_type,coalesce(c.active,0) active,coalesce(c.blocked,0) blocked,coalesce(c.parked,0) parked,
 coalesce(c.quiet,0) quiet,coalesce(c.runnable,0) runnable,coalesce(c.waiting,0) waiting,
 coalesce(p.paused,0) paused,coalesce(l.state='started' AND b.revision=1,0) spawned,
 (SELECT json_group_array(role) FROM (SELECT role FROM project_roles WHERE project_id=?2 AND worker_id=w.id ORDER BY role)) roles,
 (SELECT count(*) FROM notes_due WHERE worker_id=w.id) notes,
 (SELECT count(*) FROM inbox_messages m WHERE m.project_id=?2 AND m.recipient_worker_id=w.id AND ` + core.InboxWaitingSQL("m.") + `) messages,
 EXISTS(SELECT 1 FROM operators WHERE project_id=?2 AND worker_id=w.id) operator,
 EXISTS(SELECT 1 FROM project_roles pr WHERE pr.project_id=?2 AND pr.role='coordinator' AND pr.worker_id<>w.id
 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=?2 AND r.worker_id=pr.worker_id)) coordinator
 FROM ordered_workers w LEFT JOIN counts c ON c.worker_id=w.id
 LEFT JOIN worker_pause_state p ON p.project_id=?2 AND p.worker_id=w.id
 LEFT JOIN worker_launches l ON l.project_id=?2 AND l.worker_id=w.id
 LEFT JOIN worker_role_briefs b ON b.project_id=?2 AND b.worker_id=w.id
 WHERE NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=?2 AND r.worker_id=w.id)
 ),
 grouped AS (
 SELECT *,operator AND (SELECT count(*) FROM operators)=1 last_operator,
 messages>0 AND (?5='' OR ?5=id) AND NOT coordinator no_forward,
 CASE WHEN paused THEN 'paused'
 WHEN quiet>0 THEN 'quiet' WHEN runnable>0 THEN 'working'
 WHEN waiting>0 THEN 'waiting' WHEN blocked+parked>0 THEN 'stopped'
 WHEN roles<>'[]' OR operator THEN 'assigned'
 WHEN worker_type='permanent' OR (worker_type='' AND NOT spawned) THEN 'free'
 WHEN notes>0 OR (messages>0 AND (?5='' OR ?5=id) AND NOT coordinator) THEN 'blocked'
 ELSE 'finished' END category FROM roster
 ),
 page AS (SELECT * FROM grouped w WHERE (?6='management' OR category=?6)
 AND (?7='' OR (w.worker_rank,lower(w.name),w.id) >
 (SELECT worker_rank,lower(name),id FROM ordered_workers WHERE id=?7))
 ORDER BY w.worker_rank,lower(w.name),w.id LIMIT ?8)
 SELECT w.id,w.name,w.worker_type,w.category,w.active,w.blocked,w.parked,w.quiet,w.paused,w.roles,w.notes,w.messages,
 w.last_operator,w.no_forward,w.coordinator,coalesce(loc.kind,''),
 EXISTS(SELECT 1 FROM worker_host_wake_claims WHERE project_id=?2 AND worker_id=w.id),
 coalesce((SELECT max(updated_at) FROM jobs WHERE project_id=?2 AND worker_id=w.id),''),
 (SELECT json_group_array(id) FROM (SELECT id FROM notes_due WHERE worker_id=w.id ORDER BY id LIMIT 5)),
 (SELECT json_group_array(id) FROM (SELECT id FROM work WHERE worker_id=w.id ORDER BY
 (status='active' AND NOT waiting AND quiet) DESC,waiting DESC,id LIMIT 5)),
 (SELECT json_group_array(DISTINCT b.kind) FROM work j JOIN job_typed_blockers b
 ON b.project_id=?2 AND b.job_id=j.id WHERE j.worker_id=w.id AND j.waiting)
 FROM page w LEFT JOIN worker_wake_locations loc ON loc.project_id=?2 AND loc.worker_id=w.id
 ORDER BY w.worker_rank,lower(w.name),w.id`

func (a *api) listManagedWorkers(w http.ResponseWriter, r *http.Request, scope core.Scope, view string, limit int) {
	filter := presentation.WorkerOrderCursorKind("workers:management:" + view)
	// The forwarding destination for self-retirement differs from another worker's.
	filter += ":" + scope.WorkerID
	after, err := a.store.ParseCursor(scope, filter, r.URL.Query().Get("cursor"))
	if err != nil {
		core.WriteError(w, err)
		return
	}
	values := make([]workerValue, 0, limit+1)
	err = a.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		order, err := presentation.WorkerOrderJSON(ctx, tx, scope.ProjectID)
		if err != nil {
			return err
		}
		setting, err := opvars.ReadSetting(ctx, tx, scope.ProjectID, settingsmodel.JobQuietTimeout)
		if err != nil {
			return err
		}
		quiet, err := strconv.ParseInt(setting.Value, 10, 64)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, managementSQL, order, scope.ProjectID, time.Now().Unix(), quiet, scope.WorkerID, view, after, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			value, err := scanManagedWorker(rows, scope.ProjectID)
			if err != nil {
				return err
			}
			values = append(values, value)
			ids = append(ids, value.ID)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		presence, err := a.store.SampleAuthorizedWorkerPresence(scope.ProjectID, ids)
		if err != nil {
			return err
		}
		for i, item := range presence.Items {
			m := values[i].Management
			m.Connection = "unknown"
			if item.LastSeenAt != nil {
				m.LastContact = item.LastSeenAt.UTC().Format(time.RFC3339Nano)
				if presence.Complete {
					m.Connection = "disconnected"
				}
			}
			if item.Attached {
				m.Connection = "connected"
			}
		}
		return nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	more := len(values) > limit
	page := map[string]any{"has_more": more}
	if more {
		values = values[:limit]
		page["cursor"] = a.store.Cursor(scope, filter, values[limit-1].ID)
	}
	page["items"] = workerListForClient(r, values)
	core.WriteJSON(w, 200, page)
}

func scanManagedWorker(rows *sql.Rows, project string) (workerValue, error) {
	m := &workerview.Management{}
	v := workerValue{ProjectID: project, Management: m}
	var last, noForward, coordinator, host bool
	var roles, notes, jobs, waits, kind string
	if err := rows.Scan(&v.ID, &v.Name, &v.WorkerType, &m.Group, &m.Active, &m.Blocked, &m.Parked, &m.Quiet, &m.Paused, &roles, &m.PendingNotes, &m.MessagesToForward, &last, &noForward, &coordinator, &kind, &host, &m.LastJobChange, &notes, &jobs, &waits); err != nil {
		return v, err
	}
	for _, entry := range []struct {
		raw  string
		dest *[]string
	}{{roles, &m.Roles}, {notes, &m.NoteIDs}, {jobs, &m.JobIDs}, {waits, &m.WaitingOn}} {
		if err := json.Unmarshal([]byte(entry.raw), entry.dest); err != nil {
			return v, err
		}
	}
	if m.Active+m.Blocked+m.Parked > 0 {
		m.RetirementBlockers = append(m.RetirementBlockers, "jobs")
	}
	if m.PendingNotes > 0 {
		m.RetirementBlockers = append(m.RetirementBlockers, "notes")
	}
	if last {
		m.RetirementBlockers = append(m.RetirementBlockers, "last_operator")
	}
	if noForward {
		m.RetirementBlockers = append(m.RetirementBlockers, "no_forwarding_destination")
	}
	m.CanRetire = len(m.RetirementBlockers) == 0
	m.ChatArchive = "none"
	if core.WakeHelperManagesChatArchive(kind, host) {
		m.ChatArchive = "wake_helper"
	} else if kind != "" && coordinator {
		m.ChatArchive = "coordinator_notice"
	}
	return v, nil
}
