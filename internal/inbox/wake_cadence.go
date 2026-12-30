package inbox

import "time"

// Built-in reminder cadence: settings.inbox.reminder_first_seconds and
// settings.inbox.reminder_second_seconds replace them per project.
const (
	WakeFirstReminder = time.Hour
	WakeReminderEvery = 4 * time.Hour
)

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
