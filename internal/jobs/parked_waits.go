package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

const reviewWait = 7 * 24 * time.Hour

// Change the reminder with its wait, never on a title edit or a reassignment.
// A parked job stays parked. A question has its own answer notification.
func parkedWaitChanged(ctx context.Context, tx *sql.Tx, j job, waits []jobblocker.Entry, cleared *jobblocker.Resolution, now time.Time) error {
	if j.Status != "parked" {
		_, err := tx.ExecContext(ctx, `DELETE FROM job_parked_notices WHERE project_id=? AND job_id=?`, j.ProjectID, j.ID)
		return err
	}
	reason, due := "waiting", int64(0)
	if len(waits) == 0 {
		switch {
		case cleared == nil:
			// Give a creator time to add the wait with job_update.
			reason, due = "missing", now.Add(24*time.Hour).Unix()
		case cleared.Blocker.Kind == jobblocker.Idea || cleared.Blocker.QuestionID != "":
			reason = "sent"
		case cleared.Outcome == "job_dropped":
			reason, due = "dropped", 1
		default:
			reason, due = "ended", 1
		}
	}
	for _, w := range waits {
		if w.QuestionID == "" && (w.Kind == jobblocker.Person || w.Kind == jobblocker.Text) {
			reason, due = "review", now.Add(reviewWait).Unix()
			break
		}
	}
	return setParkedNotice(ctx, tx, j.ProjectID, j.ID, reason, due)
}

func setParkedNotice(ctx context.Context, tx *sql.Tx, project, id, reason string, due int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO job_parked_notices(project_id,job_id,reason,due_unix) VALUES(?,?,?,?)
 ON CONFLICT(project_id,job_id) DO UPDATE SET reason=excluded.reason,due_unix=excluded.due_unix`, project, id, reason, due)
	return err
}

// No startup backfill. Only older parked jobs can lack a row. Classify those
// on the same read that selects scheduled notices, and keep a durable receipt.
const parkedDue = ` FROM jobs j LEFT JOIN job_parked_notices n ON n.project_id=j.project_id AND n.job_id=j.id
 WHERE j.project_id=? AND j.status='parked'
 AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=j.project_id)
 AND (n.due_unix BETWEEN 1 AND ? OR (n.job_id IS NULL AND
 (NOT ` + jobblocker.LiveWaitSQL + ` OR (unixepoch(j.updated_at)<=? AND EXISTS(
 SELECT 1 FROM job_typed_blockers b WHERE b.project_id=j.project_id AND b.job_id=j.id AND b.kind IN ('text','person')
 AND NOT EXISTS(SELECT 1 FROM job_questions q WHERE q.project_id=b.project_id AND q.job_id=b.job_id AND q.blocker_id=b.id))))))`

type parkedNotice struct {
	id, reason string
	revision   int64
}

func parkedGroups(ctx context.Context, tx *sql.Tx, project string, now time.Time) (map[string][]parkedNotice, error) {
	rows, err := tx.QueryContext(ctx, `SELECT j.id,j.revision,coalesce(j.worker_id,''),coalesce(n.reason,
 CASE WHEN `+jobblocker.LiveWaitSQL+` THEN 'review' ELSE 'missing' END)`+parkedDue+` ORDER BY j.id`, project, now.Unix(), now.Add(-reviewWait).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := map[string][]parkedNotice{}
	for rows.Next() {
		var n parkedNotice
		var worker string
		if err := rows.Scan(&n.id, &n.revision, &worker, &n.reason); err != nil {
			return nil, err
		}
		if n.reason == "missing" {
			worker = ""
		}
		groups[worker] = append(groups[worker], n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if unassigned := groups[""]; len(unassigned) > 0 {
		delete(groups, "")
		coordinator, err := inbox.RoleHolder(ctx, tx, project, inbox.RoleCoordinator)
		if err != nil {
			return nil, err
		}
		if coordinator != "" {
			groups[coordinator] = append(groups[coordinator], unassigned...)
		}
	}
	return groups, nil
}

func sendParkedNotices(ctx context.Context, tx *sql.Tx, project string, now time.Time) error {
	// Re-read under the writer. A wait, status or recipient may have changed.
	groups, err := parkedGroups(ctx, tx, project, now)
	if err != nil {
		return err
	}
	scope := core.Scope{ProjectID: project, PrincipalID: "service-job-blockers"}
	for worker, notices := range groups {
		var body strings.Builder
		body.WriteString("Please review these parked jobs. They stay parked until someone decides to resume them.")
		for _, n := range notices {
			reason := "last wait ended"
			switch n.reason {
			case "missing":
				reason = "no wait recorded. Add a wait or mark it as an idea"
			case "review":
				reason = "check whether the wait still applies"
			case "dropped":
				reason = "the job it waited for was dropped"
			}
			line := "\n" + n.id + " — " + reason
			if body.Len()+len(line) > inbox.MaxBodyBytes {
				break
			}
			body.WriteString(line)
			if err := setParkedNotice(ctx, tx, project, n.id, "sent", 0); err != nil {
				return err
			}
		}
		key := fmt.Sprintf("parked:%s:%d", notices[0].id, notices[0].revision)
		if _, err := inbox.PublishControllerMessage(ctx, tx, scope, key, worker, body.String()); err != nil {
			return err
		}
	}
	return nil
}

func (c *CommandDeadlines) notifyParked(ctx context.Context, now time.Time) error {
	var due []string
	err := c.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		due = nil
		rows, err := tx.QueryContext(ctx, `SELECT id FROM projects WHERE NOT EXISTS(SELECT 1 FROM project_archives WHERE project_id=projects.id)`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var project string
			if err := rows.Scan(&project); err != nil {
				return err
			}
			groups, err := parkedGroups(ctx, tx, project, now)
			if err != nil {
				return err
			}
			if len(groups) > 0 {
				due = append(due, project)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	for _, p := range due {
		err = errors.Join(err, c.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error { return sendParkedNotices(ctx, tx, p, now) }))
	}
	return err
}
