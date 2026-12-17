package inbox

import (
	"context"
	"database/sql"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Built-in reminder cadence: settings.inbox.reminder_first_seconds and
// settings.inbox.reminder_second_seconds replace them per project.
const (
	WakeFirstReminder = time.Hour
	WakeReminderEvery = 4 * time.Hour
)

// ReminderCadence reads a project's reminder settings in tx. An unreadable
// value keeps its built-in default.
func ReminderCadence(ctx context.Context, tx *sql.Tx, project string) (first, every time.Duration) {
	first, every = WakeFirstReminder, WakeReminderEvery
	if seconds, err := opvars.IntSetting(ctx, tx, project, settingsmodel.ReminderFirst); err == nil {
		first = time.Duration(seconds) * time.Second
	}
	if seconds, err := opvars.IntSetting(ctx, tx, project, settingsmodel.ReminderSecond); err == nil {
		every = time.Duration(seconds) * time.Second
	}
	return first, every
}

// ReminderCadenceDB reads ReminderCadence in its own read snapshot.
func ReminderCadenceDB(ctx context.Context, db *sql.DB, project string) (first, every time.Duration) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WakeFirstReminder, WakeReminderEvery
	}
	defer tx.Rollback()
	return ReminderCadence(ctx, tx, project)
}

// WakeReminderDue reports when to remind about a worker's current backlog.
// An oldest delivery newer than the last reminder starts a fresh cadence.
func WakeReminderDue(now, oldest, last time.Time, first, every time.Duration) bool {
	if oldest.IsZero() {
		return false
	}
	due := oldest.Add(first)
	if !last.Before(oldest) {
		due = last.Add(every)
	}
	return !now.Before(due)
}
