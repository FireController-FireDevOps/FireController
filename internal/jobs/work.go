package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const (
	workWorking = "working"
	workWaiting = "waiting"
	workNobody  = "nobody"
)

// jobWork says whether an unfinished job is being worked on, from what
// FireController recorded and never from what a worker says about it. See
// docs/job-state.md#who-is-working-on-it.
type jobWork struct {
	State string `json:"state"`
	// Reason says why nobody is working on it: parked, stopped, unassigned,
	// worker_paused, worker_retired, quiet, or after FireController asked the
	// worker about it, unreachable or no_answer.
	Reason       string `json:"reason"`
	ApprovedWork string `json:"approved_work"`
	// ApprovedBy is the worker that wrote the approved work down.
	ApprovedBy  string `json:"approved_by"`
	LastMovedAt string `json:"last_moved_at"`
}

// readJobWork returns the work state of the given jobs, without finished ones.
func readJobWork(ctx context.Context, tx *sql.Tx, project string, ids []string, now time.Time) (map[string]*jobWork, error) {
	setting, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.JobQuietTimeout)
	if err != nil {
		return nil, err
	}
	quietDefault, err := strconv.ParseInt(setting.Value, 10, 64)
	if err != nil {
		return nil, err
	}
	wanted, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT j.id,j.status,coalesce(j.worker_id,''),coalesce(f.approved_work,''),coalesce(f.approved_by,''),`+jobblocker.QuietSinceSQL+`,
		coalesce(nullif(c.quiet_timeout_seconds,0),?)+`+jobblocker.QuietDelaySQL+`,`+jobblocker.HoldUntilSQL+`,`+jobblocker.LiveWaitSQL+`,`+jobblocker.StandingWaitSQL+`,
		EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=j.project_id AND r.worker_id=j.worker_id),
		EXISTS(SELECT 1 FROM worker_pause_state p WHERE p.project_id=j.project_id AND p.worker_id=j.worker_id AND p.paused=1),
		coalesce((SELECT l.kind FROM job_log l WHERE l.project_id=j.project_id AND l.job_id=j.id AND l.worker_id=j.worker_id
		 AND l.kind IN ('unreachable','no_answer') AND unixepoch(l.created_at)>=`+jobblocker.QuietSinceSQL+` ORDER BY l.sequence DESC LIMIT 1),'quiet')
		FROM jobs j LEFT JOIN job_wait_clocks c ON c.project_id=j.project_id AND c.job_id=j.id
		LEFT JOIN job_finish f ON f.project_id=j.project_id AND f.job_id=j.id
		WHERE j.project_id=? AND j.id IN (SELECT value FROM json_each(?)) AND j.status<>'completed'`, quietDefault, project, string(wanted))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]*jobWork{}
	for rows.Next() {
		var id, status, worker, silence string
		var moved, timeout, heldUntil int64
		var waits, standing, retired, paused bool
		work := &jobWork{State: workNobody}
		if err := rows.Scan(&id, &status, &worker, &work.ApprovedWork, &work.ApprovedBy, &moved, &timeout, &heldUntil, &waits, &standing, &retired, &paused, &silence); err != nil {
			return nil, err
		}
		work.LastMovedAt = time.Unix(moved, 0).UTC().Format(time.RFC3339)
		switch {
		case standing || waits && status != "parked":
			work.State = workWaiting
		case status == "parked":
			work.Reason = "parked"
		case status == "blocked":
			work.Reason = "stopped"
		case worker == "":
			work.Reason = "unassigned"
		case retired:
			work.Reason = "worker_retired"
		case paused:
			work.Reason = "worker_paused"
		case now.Unix() < heldUntil:
			work.State = workWaiting
		case now.Unix() >= moved+timeout:
			work.Reason = silence
		default:
			work.State = workWorking
		}
		found[id] = work
	}
	return found, rows.Err()
}
