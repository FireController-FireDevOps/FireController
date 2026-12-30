package instancehealth

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestOperatorReminderWithoutDeliveryKeepsBudgetAndSpacing(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	opened := stamp(now.Add(-reminderInterval))
	exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('home','Operations',17,'example/home')`)
	exec(`INSERT INTO workers(project_id,id,name) VALUES('home','operator','Operator')`)
	exec(`INSERT INTO instance_health_settings(id,operations_home_project_id,actor_id,updated_at) VALUES(1,'home','fixture',?)`, opened)
	exec(`INSERT INTO instance_operators(project_id,worker_id) VALUES('home','operator')`)
	exec(`INSERT INTO worker_retirements(project_id,worker_id,actor_id,retired_at) VALUES('home','operator','fixture',?)`, now.Format(time.RFC3339Nano))
	exec(`INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,
		resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
		VALUES('fixture-issue','backup_local','','warning','open',?,?,1,'Fixture issue','','',?,0,'','','')`, opened, opened, opened)
	poll := func(at time.Time) {
		t.Helper()
		err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			ops, err := readOperators(ctx, tx)
			if err != nil {
				return err
			}
			return remind(ctx, tx, ops, at, nil)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(wantReminders, wantMessages int, attempted time.Time) {
		t.Helper()
		var reminders, messages int
		var last string
		if err := store.DB().QueryRowContext(ctx, `SELECT reminders,last_reminder_at,
			(SELECT count(*) FROM inbox_messages WHERE project_id='home') FROM instance_health_issues WHERE id='fixture-issue'`).Scan(&reminders, &last, &messages); err != nil {
			t.Fatal(err)
		}
		if reminders != wantReminders || messages != wantMessages || last != stamp(attempted) {
			t.Fatalf("reminders=%d messages=%d last=%q; want %d %d %q", reminders, messages, last, wantReminders, wantMessages, stamp(attempted))
		}
	}
	poll(now)
	check(0, 0, now)

	// The existing operator becomes active again; do not involve a new roster.
	exec(`DELETE FROM worker_retirements WHERE project_id='home' AND worker_id='operator'`)
	poll(now.Add(reminderInterval - time.Second))
	check(0, 0, now)
	poll(now.Add(reminderInterval))
	check(1, 1, now.Add(reminderInterval))

	// A report can commit before operators are available. The first notice
	// on a later poll must carry the same evidence as immediate delivery.
	exec(`INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,
		resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
		VALUES('delayed','controller_fault','home/worker','warning','open',?,?,1,'fixture_failure','','','',0,'','','')`, opened, opened)
	poll(now.Add(reminderInterval))
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM inbox_messages WHERE body LIKE '%Likely cause:%'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("delayed fault notices with triage = %d: %v", count, err)
	}
}
