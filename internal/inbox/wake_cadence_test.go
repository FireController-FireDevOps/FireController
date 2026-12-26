package inbox

import (
	"testing"
	"time"
)

func TestWakeReminderDueUsesTheGivenCadence(t *testing.T) {
	oldest := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		now, last   time.Time
		first, next time.Duration
		due         bool
	}{
		"before first":        {oldest.Add(29 * time.Minute), time.Time{}, 30 * time.Minute, time.Hour, false},
		"first due":           {oldest.Add(30 * time.Minute), time.Time{}, 30 * time.Minute, time.Hour, true},
		"later spacing":       {oldest.Add(80 * time.Minute), oldest.Add(30 * time.Minute), 30 * time.Minute, time.Hour, false},
		"later spacing due":   {oldest.Add(90 * time.Minute), oldest.Add(30 * time.Minute), 30 * time.Minute, time.Hour, true},
		"built-in first hour": {oldest.Add(59 * time.Minute), time.Time{}, WakeFirstReminder, WakeReminderEvery, false},
	} {
		if got := WakeReminderDue(c.now, oldest, c.last, c.first, c.next); got != c.due {
			t.Error(name, got)
		}
	}
}
