package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/joblog"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const (
	jobQuietKind      = "job_quiet"
	workerStartupKind = "worker_startup_missing"
)

type jobAttention struct {
	project, id, job, launcher string
}

// A job is quiet when it should be moving and isn't: an active job without a
// wait, or one that stands still although the user approved work left on it.
const quietJobQuery = ` FROM jobs j LEFT JOIN job_wait_clocks c ON c.project_id=j.project_id AND c.job_id=j.id
	LEFT JOIN job_finish f ON f.project_id=j.project_id AND f.job_id=j.id
	WHERE j.project_id=?1 AND j.status IN ('active','blocked','parked')
	AND CASE WHEN j.status='active' THEN NOT ` + jobblocker.LiveWaitSQL + `
	 WHEN coalesce(f.approved_work,'')='' THEN 0
	 WHEN j.status='blocked' THEN NOT ` + jobblocker.LiveWaitSQL + `
	 ELSE NOT ` + jobblocker.StandingWaitSQL + ` END
	AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=j.project_id)
	AND ` + jobblocker.QuietSinceSQL + `
	    +coalesce(nullif(c.quiet_timeout_seconds,0),?2)
        +` + jobblocker.QuietDelaySQL + `-max(0,` + jobblocker.HoldUntilSQL + `-?3)<=?3`

const missingStartupQuery = ` FROM worker_startup_receipts s
	JOIN worker_launches l ON l.project_id=s.project_id AND l.id=s.launch_id
	JOIN jobs j ON j.project_id=l.project_id AND j.id=l.job_id AND j.worker_id=l.worker_id
	WHERE l.instance_id=? AND s.received_unix=0 AND s.deadline_unix<=?
	AND j.status IN ('active','blocked')
	AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=l.project_id)
	AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=l.project_id AND r.worker_id=l.worker_id)`

func (m *Monitor) findJobAttention(ctx context.Context, tx *sql.Tx, now time.Time, scan issueScan) ([]finding, error) {
	quiet := finding{kind: jobQuietKind, ok: true, keep: map[string]bool{}}
	startup := finding{kind: workerStartupKind, ok: true}
	var startupTargets []jobAttention
	readTargets := func(rows *sql.Rows, targets *[]jobAttention) error {
		defer rows.Close()
		for rows.Next() {
			var target jobAttention
			if err := rows.Scan(&target.project, &target.id, &target.job, &target.launcher); err != nil {
				return err
			}
			*targets = append(*targets, target)
		}
		return rows.Err()
	}
	// Check existing conditions by exact keys even when intake is bounded.
	// This stops reminders immediately on the first evaluation after a recovery.
	quietOpen, err := scan.open(ctx, tx, jobQuietKind)
	if err != nil {
		return nil, err
	}
	startupOpen, err := scan.open(ctx, tx, workerStartupKind)
	if err != nil {
		return nil, err
	}
	defaults := map[string]int64{}
	quietDefault := func(project string) (int64, error) {
		if seconds, ok := defaults[project]; ok {
			return seconds, nil
		}
		value, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.JobQuietTimeout)
		if err != nil {
			return 0, err
		}
		seconds, err := strconv.ParseInt(value.Value, 10, 64)
		if err == nil {
			defaults[project] = seconds
		}
		return seconds, err
	}
	for _, issue := range quietOpen {
		project, job, ok := strings.Cut(issue.Subject, "/")
		if !ok {
			continue
		}
		seconds, err := quietDefault(project)
		if err != nil {
			return nil, err
		}
		var held bool
		err = tx.QueryRowContext(ctx, `SELECT `+jobblocker.HoldUntilSQL+`>?3`+quietJobQuery+` AND j.id=?4`, project, seconds, now.Unix(), job).Scan(&held)
		if !errors.Is(err, sql.ErrNoRows) {
			if err != nil {
				return nil, err
			}
			if held {
				quiet.keep[issue.Subject] = true
				continue
			}
			if err = addJobAttention(ctx, tx, now, &quiet, jobAttention{project: project, id: job, job: job}); err != nil {
				return nil, err
			}
		}
	}
	for _, issue := range startupOpen {
		project, launch, ok := strings.Cut(issue.Subject, "/")
		if !ok {
			continue
		}
		target := jobAttention{project: project, id: launch}
		err := tx.QueryRowContext(ctx, `SELECT l.job_id,s.launcher_worker_id`+missingStartupQuery+` AND l.project_id=? AND l.id=?`,
			m.store.InstanceID(), now.Unix(), project, launch).Scan(&target.job, &target.launcher)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		startupTargets = append(startupTargets, target)
	}

	rows, err := tx.QueryContext(ctx, `SELECT l.project_id,l.id,l.job_id,s.launcher_worker_id`+missingStartupQuery+`
	AND NOT EXISTS(SELECT 1 FROM instance_health_issues i WHERE i.state='open' AND i.kind=? AND i.subject=l.project_id||'/'||l.id)
	ORDER BY s.deadline_unix,l.project_id,l.id LIMIT 50`, m.store.InstanceID(), now.Unix(), workerStartupKind)
	if err != nil {
		return nil, err
	}
	if err = readTargets(rows, &startupTargets); err != nil {
		return nil, err
	}
	for _, target := range startupTargets {
		if err = addJobAttention(ctx, tx, now, &startup, target); err != nil {
			return nil, err
		}
	}

	rows, err = tx.QueryContext(ctx, `SELECT p.id FROM projects p
	WHERE NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id)
	AND (EXISTS(SELECT 1 FROM jobs j WHERE j.project_id=p.id AND j.status='active')
	 OR EXISTS(SELECT 1 FROM job_finish f WHERE f.project_id=p.id AND f.approved_work<>''))
	ORDER BY (p.id<=?),p.id LIMIT 32`, m.quietProject)
	if err != nil {
		return nil, err
	}
	var projects []string
	for rows.Next() {
		var project string
		if err = rows.Scan(&project); err != nil {
			rows.Close()
			return nil, err
		}
		projects = append(projects, project)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	budget := 50
	for _, project := range projects {
		m.quietProject = project
		seconds, err := quietDefault(project)
		if err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT j.project_id,j.id,j.id,''`+quietJobQuery+`
        AND `+jobblocker.HoldUntilSQL+`<=?3
		AND NOT EXISTS(SELECT 1 FROM instance_health_issues i WHERE i.state='open' AND i.kind=? AND i.subject=j.project_id||'/'||j.id)
		ORDER BY j.id LIMIT ?`, project, seconds, now.Unix(), jobQuietKind, budget)
		if err != nil {
			return nil, err
		}
		var targets []jobAttention
		if err = readTargets(rows, &targets); err != nil {
			return nil, err
		}
		for _, target := range targets {
			if err = addJobAttention(ctx, tx, now, &quiet, target); err != nil {
				return nil, err
			}
		}
		budget -= len(targets)
		if budget == 0 {
			break
		}
	}
	return []finding{quiet, startup}, nil
}

func addJobAttention(ctx context.Context, tx *sql.Tx, now time.Time, f *finding, target jobAttention) error {
	subject := target.project + "/" + target.id
	owner := ""
	if target.launcher != "" {
		err := tx.QueryRowContext(ctx, `SELECT w.id FROM workers w WHERE w.project_id=? AND w.id=?
		AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)`, target.project, target.launcher).Scan(&owner)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	var err error
	if owner == "" {
		owner, err = jobBlockerOwner(ctx, tx, target.project, target.job, "")
		if err != nil {
			return err
		}
	}
	old, err := readOpenIssue(ctx, tx, f.kind, subject)
	detail := fmt.Sprintf("Job %s has had no progress within its quiet-work threshold.", target.job)
	assignee := ""
	standing, unchecked := "", false
	if f.kind == jobQuietKind && (err == nil || errors.Is(err, sql.ErrNoRows)) {
		var approved string
		if err := tx.QueryRowContext(ctx, `SELECT CASE j.status WHEN 'active' THEN '' ELSE j.status END,coalesce(f.approved_work,''),coalesce(f.needs_check=1 AND f.delivered<>'' AND f.check_state='',0)
			FROM jobs j LEFT JOIN job_finish f ON f.project_id=j.project_id AND f.job_id=j.id WHERE j.project_id=? AND j.id=?`, target.project, target.job).Scan(&standing, &approved, &unchecked); err != nil {
			return err
		}
		if unchecked {
			detail = fmt.Sprintf("Job %s has its result and waits for a check. Ask a chat that didn't build it to compare the result with done_when and record the check.", target.job)
		}
		if standing != "" {
			// Whoever stopped it won't move it, so the coordinator hears.
			coordinator, err := pausedJobOwner(ctx, tx, target.project, target.job, "")
			if err != nil {
				return err
			}
			owner = coordinator
			detail = fmt.Sprintf("Job %s is %s, but has approved work that nobody is doing: %s. Get it going, or add the job, PR or CI it waits for. If it is done, or the user said not now, empty approved_work and write down why.", target.job, standing, short(approved, 100))
		}
	}
	if f.kind == jobQuietKind && standing == "" && (err == nil || errors.Is(err, sql.ErrNoRows)) {
		if assignee, err = jobAssignee(ctx, tx, target.project, target.job); err != nil {
			return err
		}
		paused, reason, err := core.WorkerPauseReason(ctx, tx, target.project, assignee)
		if err != nil {
			return err
		}
		if paused {
			// Nobody wakes a paused worker, so the coordinator hears instead.
			if owner, err = pausedJobOwner(ctx, tx, target.project, target.job, assignee); err != nil {
				return err
			}
			detail += fmt.Sprintf(" Its assigned worker %s is paused and won't act on it. Give the job to another worker, park it, or resume that worker.", assignee)
			if reason = strings.Join(strings.Fields(reason), " "); reason != "" {
				detail += " Pause reason: " + reason
			}
		} else if assignee != "" && assignee != owner {
			// The assigned agent hears first. Its creator takes over from the
			// first reminder, while the agent's own notice stays pending.
			first, _ := inbox.ReminderCadence(ctx, tx, target.project)
			if old.NotifiedAt != "" && old.Recipient == assignee {
				delay, err := jobUsageDelay(ctx, tx, target.project, target.job, parse(old.NotifiedAt).Unix())
				if err != nil {
					return err
				}
				first += delay
			}
			if owner == "" || old.Recipient == "" || old.Recipient == assignee && (old.NotifiedAt == "" || now.Before(parse(old.NotifiedAt).Add(first))) {
				owner = assignee
			} else {
				detail += fmt.Sprintf(" Its assigned worker %s has not moved it. Check on that worker or reassign the job.", assignee)
			}
		}
		if assignee != "" && !paused {
			if err := recordQuiet(ctx, tx, now, target, assignee); err != nil {
				return err
			}
		}
		if assignee != "" && owner == assignee && !paused {
			if unchecked {
				detail += " It is assigned to you."
			} else {
				detail += " It is assigned to you: carry on until it is done and record progress, or add what it is waiting on. Park it only if it can't be worked on now."
			}
		}
	}
	if err == nil && old.Recipient != "" && old.Recipient != owner && old.Recipient != assignee {
		if err = inbox.SupersedeHealthAttention(ctx, tx, target.project, old.ID); err != nil {
			return err
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if f.kind == workerStartupKind {
		detail = fmt.Sprintf("The worker launch for job %s missed its startup receipt deadline.", target.job)
	}
	f.problems = append(f.problems, observation{kind: f.kind, subject: subject, detail: detail, project: target.project, recipient: owner, severity: "warning"})
	return nil
}

// pausedJobOwner picks who hears about a quiet job whose assignee is paused:
// the project's coordinator, then the job's creator, but never a paused worker.
// With neither, the job shows as stuck work on the project page.
func pausedJobOwner(ctx context.Context, tx *sql.Tx, project, job, assignee string) (string, error) {
	coordinator, err := inbox.RoleHolder(ctx, tx, project, inbox.RoleCoordinator)
	if err != nil {
		return "", err
	}
	creator, err := jobBlockerOwner(ctx, tx, project, job, assignee)
	if err != nil {
		return "", err
	}
	for _, worker := range []string{coordinator, creator} {
		if worker == "" || worker == assignee {
			continue
		}
		paused, _, err := core.WorkerPauseReason(ctx, tx, project, worker)
		if err != nil {
			return "", err
		}
		if !paused {
			return worker, nil
		}
	}
	return "", nil
}

// jobAssignee returns the job's assigned worker, or "" without an active one.
func jobAssignee(ctx context.Context, tx *sql.Tx, project, job string) (string, error) {
	var worker string
	err := tx.QueryRowContext(ctx, `SELECT j.worker_id FROM jobs j WHERE j.project_id=? AND j.id=? AND coalesce(j.worker_id,'')<>''
 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=j.project_id AND r.worker_id=j.worker_id)`, project, job).Scan(&worker)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return worker, err
}

// noAnswerAfter is how long an agent has to react to being asked about a job.
const noAnswerAfter = 4 * time.Hour

// recordQuiet puts what happened in the job's history, once each until the job
// moves again: its agent was asked, could not be reached, or did not answer.
// The job page reads it from there.
func recordQuiet(ctx context.Context, tx *sql.Tx, now time.Time, target jobAttention, assignee string) error {
	var revision int64
	var asked, unreached, unanswered int64
	if err := tx.QueryRowContext(ctx, `SELECT j.revision,
		coalesce(max(CASE l.kind WHEN ? THEN unixepoch(l.created_at) END),0),
		coalesce(max(CASE l.kind WHEN ? THEN 1 END),0),coalesce(max(CASE l.kind WHEN ? THEN 1 END),0)
		FROM jobs j LEFT JOIN job_wait_clocks c ON c.project_id=j.project_id AND c.job_id=j.id
		LEFT JOIN job_log l ON l.project_id=j.project_id AND l.job_id=j.id AND l.worker_id=? AND unixepoch(l.created_at)>=`+jobblocker.QuietSinceSQL+`
		WHERE j.project_id=? AND j.id=? GROUP BY j.revision`, joblog.Quiet, joblog.Unreachable, joblog.NoAnswer, assignee, target.project, target.job).
		Scan(&revision, &asked, &unreached, &unanswered); err != nil {
		return err
	}
	if unreached+unanswered > 0 {
		return nil
	}
	reachable, err := core.WorkerReachable(ctx, tx, target.project, assignee)
	if err != nil {
		return err
	}
	if reachable {
		var failed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_health_issues WHERE kind='wake_failed' AND state='open' AND subject=?)`,
			target.project+"/"+assignee).Scan(&failed); err != nil {
			return err
		}
		reachable = !failed
	}
	kind := ""
	switch {
	case !reachable:
		kind = joblog.Unreachable
	case asked == 0:
		kind = joblog.Quiet
	default:
		delay, err := jobUsageDelay(ctx, tx, target.project, target.job, asked)
		if err != nil {
			return err
		}
		if now.Before(time.Unix(asked, 0).Add(noAnswerAfter + delay)) {
			return nil
		}
		kind = joblog.NoAnswer
	}
	return joblog.Append(ctx, tx, joblog.Job{Project: target.project, ID: target.job, Revision: revision}, servicePrincipal, assignee, now.UTC().Format(time.RFC3339Nano), joblog.Entry{Kind: kind})
}
