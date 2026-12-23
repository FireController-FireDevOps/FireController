package inbox

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// NoteFriction is the phase label agents put on a mistakes log note.
const NoteFriction = "friction"

type frictionLog struct {
	project, oldest, reminded string
	open                      int
	waiting                   bool
}

// RemindFrictionReviews asks each project's coordinator to review its open
// mistakes log. The reminder waits in the inbox and wakes nobody. A new one
// replaces the last, and it goes away once every entry is closed.
func RemindFrictionReviews(ctx context.Context, store *core.Store, now time.Time) error {
	var logs []frictionLog
	if err := store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		logs, err = readFrictionLogs(ctx, tx, "")
		return err
	}); err != nil {
		return err
	}
	for _, found := range logs {
		if found.open == 0 && !found.waiting {
			continue
		}
		// Read again: an entry may have been closed since the scan.
		if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			current, err := readFrictionLogs(ctx, tx, found.project)
			if err != nil || len(current) == 0 {
				return err
			}
			return remindFrictionReview(ctx, tx, current[0], now)
		}); err != nil {
			return err
		}
	}
	return nil
}

func readFrictionLogs(ctx context.Context, tx *sql.Tx, project string) ([]frictionLog, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.id,
 (SELECT count(*) FROM notes n WHERE n.project_id=p.id AND n.status='pending' AND n.phase=?1),
 coalesce((SELECT min(n.created_at) FROM notes n WHERE n.project_id=p.id AND n.status='pending' AND n.phase=?1),''),
 coalesce((SELECT max(m.created_at) FROM inbox_branch_notices c JOIN inbox_messages m ON m.project_id=c.project_id AND m.id=c.message_id
  WHERE c.project_id=p.id AND c.kind='friction_review'),''),
 EXISTS(SELECT 1 FROM inbox_branch_notices c WHERE c.project_id=p.id AND c.kind='friction_review' AND c.inactive=0)
 FROM projects p WHERE (?2='' OR p.id=?2) AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id)
 ORDER BY p.id`, NoteFriction, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var logs []frictionLog
	for rows.Next() {
		var log frictionLog
		if err := rows.Scan(&log.project, &log.open, &log.oldest, &log.reminded, &log.waiting); err != nil {
			return nil, err
		}
		logs = append(logs, log)
	}
	return logs, rows.Err()
}

func remindFrictionReview(ctx context.Context, tx *sql.Tx, log frictionLog, now time.Time) error {
	// An unreadable setting returns the default with the error.
	days, err := opvars.IntSetting(ctx, tx, log.project, settingsmodel.FrictionDays)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if log.open == 0 || days == 0 {
		return withdrawFrictionReview(ctx, tx, log.project)
	}
	oldest, err := time.Parse(time.RFC3339Nano, log.oldest)
	if err != nil {
		return core.Fail("storage_unavailable", "Stored note timestamp is unavailable.", 500)
	}
	due := oldest
	if log.reminded != "" {
		last, err := time.Parse(time.RFC3339Nano, log.reminded)
		if err != nil {
			return core.Fail("storage_unavailable", "Stored inbox timestamp is unavailable.", 500)
		}
		if last.After(due) {
			due = last
		}
	}
	if now.Before(due.AddDate(0, 0, days)) {
		return nil
	}
	worker, err := RoleHolder(ctx, tx, log.project, RoleCoordinator)
	if err != nil || worker == "" {
		return err
	}
	if err := withdrawFrictionReview(ctx, tx, log.project); err != nil {
		return err
	}
	entries := "1 mistakes log entry is open"
	if log.open > 1 {
		entries = fmt.Sprintf("%d mistakes log entries are open", log.open)
	}
	body := entries + ", the oldest from " + oldest.UTC().Format("2 January 2006") + ". List them with `note_list` (phase `friction`, `all_workers` true) or `fc notes list --all-workers --phase friction`.\n\n" +
		"Group repeats and fix the cause where you can. Then close each entry with `note_update`: `consumed` when it is fixed or has become a job, `dismissed` with a reason when it is dropped. " +
		"A new rule needs a repeated problem and should replace an old rule. Tell the user only about rule changes or choices that are theirs.\n\n" +
		"This message wakes nobody."
	scope := core.Scope{ProjectID: log.project, PrincipalID: "service-friction-review"}
	return PublishBranchNotice(ctx, tx, scope, "coordinator:friction-review:"+now.UTC().Format(time.RFC3339Nano), worker, body, NoticeFrictionReview, "", 0, "", true)
}

func withdrawFrictionReview(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, `UPDATE inbox_branch_notices SET inactive=1
 WHERE project_id=? AND kind='friction_review' AND inactive=0`, project)
	return err
}
