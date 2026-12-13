package inbox

import "time"

const (
	WakeFirstReminder = time.Hour
	WakeReminderEvery = 4 * time.Hour
)

// WakeReminderDue reports when to remind about a worker's current backlog.
// An oldest delivery newer than the last reminder starts a fresh cadence.
func WakeReminderDue(now, oldest, last time.Time) bool {
	if oldest.IsZero() {
		return false
	}
	due := oldest.Add(WakeFirstReminder)
	if !last.Before(oldest) {
		due = last.Add(WakeReminderEvery)
	}
	return !now.Before(due)
}
