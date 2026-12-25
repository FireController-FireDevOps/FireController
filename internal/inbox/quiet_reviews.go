package inbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// NoteFriction is the phase label agents put on a mistakes log note.
const NoteFriction = "friction"

// A quietReview asks a project's coordinator to look over something once in a
// while. The reminder waits in the inbox and wakes nobody. A new one replaces
// the last, and it goes away once there is nothing to look over.
type quietReview struct {
	kind, setting, principal, key string
	// facts selects, for project p, how many things there are and the time the
	// wait counts from.
	facts string
	// settled withdraws a reminder once that time moves past it.
	settled bool
	body    func(count int, since time.Time) string
}

var frictionReview = quietReview{
	kind: NoticeFrictionReview, setting: settingsmodel.FrictionDays, principal: "service-friction-review", key: "coordinator:friction-review:",
	facts: `(SELECT count(*) FROM notes n WHERE n.project_id=p.id AND n.status='pending' AND n.phase='` + NoteFriction + `'),
 coalesce((SELECT min(n.created_at) FROM notes n WHERE n.project_id=p.id AND n.status='pending' AND n.phase='` + NoteFriction + `'),'')`,
	body: func(count int, since time.Time) string {
		entries := "1 mistakes log entry is open"
		if count > 1 {
			entries = fmt.Sprintf("%d mistakes log entries are open", count)
		}
		return entries + ", the oldest from " + since.UTC().Format("2 January 2006") + ". List them with `note_list` (phase `friction`, `all_workers` true) or `fc notes list --all-workers --phase friction`.\n\n" +
			"Group repeats and fix the cause where you can. Then close each entry with `note_update`: `consumed` when it is fixed or has become a job, `dismissed` with a reason when it is dropped. " +
			"A new rule needs a repeated problem and should replace an old rule. Tell the user only about rule changes or choices that are theirs.\n\n" +
			"This message wakes nobody."
	},
}

// The top of the Project page is written by hand, so somebody has to look at it.
var projectReview = quietReview{
	kind: NoticeProjectReview, setting: settingsmodel.ProjectReviewDays, principal: "service-project-review", key: "coordinator:project-review:", settled: true,
	facts: `(SELECT count(*) FROM project_map_entries e WHERE e.project_id=p.id AND e.archived=0 AND json_extract(e.state_json,'$.placement') IS NOT NULL),
 coalesce((SELECT max(json_extract(e.state_json,'$.updated_at')) FROM project_map_entries e WHERE e.project_id=p.id AND e.archived=0 AND json_extract(e.state_json,'$.placement') IS NOT NULL),'')`,
	body: func(_ int, since time.Time) string {
		return "The top of the Project page was last updated on " + since.UTC().Format("2 January 2006") + ". Read it with `map_overview_read` or `fc map overview`.\n\n" +
			"Check the goal, the big pieces of work and the areas against where the project is now, and correct what moved with `map_entry_update`. " +
			"If it is all still right, there is nothing to do until the next reminder.\n\n" +
			"This message wakes nobody."
	},
}

type quietReviewState struct {
	project, since, reminded string
	count                    int
	waiting                  bool
}

// RemindReviews sends each project's coordinator the quiet reminders that are due.
func RemindReviews(ctx context.Context, store *core.Store, now time.Time) error {
	return errors.Join(frictionReview.remindAll(ctx, store, now), projectReview.remindAll(ctx, store, now))
}

func (q quietReview) remindAll(ctx context.Context, store *core.Store, now time.Time) error {
	var states []quietReviewState
	if err := store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		states, err = q.read(ctx, tx, "")
		return err
	}); err != nil {
		return err
	}
	for _, found := range states {
		if found.count == 0 && !found.waiting {
			continue
		}
		// Read again: it may have changed since the scan.
		if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			current, err := q.read(ctx, tx, found.project)
			if err != nil || len(current) == 0 {
				return err
			}
			return q.remind(ctx, tx, current[0], now)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (q quietReview) read(ctx context.Context, tx *sql.Tx, project string) ([]quietReviewState, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.id,`+q.facts+`,
 coalesce((SELECT max(m.created_at) FROM inbox_branch_notices c JOIN inbox_messages m ON m.project_id=c.project_id AND m.id=c.message_id
  WHERE c.project_id=p.id AND c.kind=?1),''),
 EXISTS(SELECT 1 FROM inbox_branch_notices c WHERE c.project_id=p.id AND c.kind=?1 AND c.inactive=0)
 FROM projects p WHERE (?2='' OR p.id=?2) AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id)
 ORDER BY p.id`, q.kind, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var states []quietReviewState
	for rows.Next() {
		var state quietReviewState
		if err := rows.Scan(&state.project, &state.count, &state.since, &state.reminded, &state.waiting); err != nil {
			return nil, err
		}
		states = append(states, state)
	}
	return states, rows.Err()
}

func (q quietReview) remind(ctx context.Context, tx *sql.Tx, state quietReviewState, now time.Time) error {
	// An unreadable setting returns the default with the error.
	days, err := opvars.IntSetting(ctx, tx, state.project, q.setting)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if state.count == 0 || days == 0 {
		return q.withdraw(ctx, tx, state.project)
	}
	since, err := time.Parse(time.RFC3339Nano, state.since)
	if err != nil {
		return core.Fail("storage_unavailable", "Stored review timestamp is unavailable.", 500)
	}
	due := since
	if state.reminded != "" {
		last, err := time.Parse(time.RFC3339Nano, state.reminded)
		if err != nil {
			return core.Fail("storage_unavailable", "Stored inbox timestamp is unavailable.", 500)
		}
		if last.After(due) {
			due = last
		} else if q.settled && state.waiting {
			if err := q.withdraw(ctx, tx, state.project); err != nil {
				return err
			}
		}
	}
	if now.Before(due.AddDate(0, 0, days)) {
		return nil
	}
	worker, err := RoleHolder(ctx, tx, state.project, RoleCoordinator)
	if err != nil || worker == "" {
		return err
	}
	if err := q.withdraw(ctx, tx, state.project); err != nil {
		return err
	}
	scope := core.Scope{ProjectID: state.project, PrincipalID: q.principal}
	return PublishBranchNotice(ctx, tx, scope, q.key+now.UTC().Format(time.RFC3339Nano), worker, q.body(state.count, since), q.kind, "", 0, "", true)
}

func (q quietReview) withdraw(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, `UPDATE inbox_branch_notices SET inactive=1
 WHERE project_id=? AND kind=? AND inactive=0`, project, q.kind)
	return err
}
