package reviewruntime

import (
	"testing"
	"time"
)

// The clock can step back to before a review started while it runs. A stored
// finish before the start is refused everywhere, so the measured running time
// decides then, and only then.
func TestCLIFinishTimeSurvivesAClockSteppingBack(t *testing.T) {
	started := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		finished, want time.Time
		ran            time.Duration
	}{
		{"steady clock", started.Add(4 * time.Minute), started.Add(4 * time.Minute), 4 * time.Minute},
		{"stepped back before the start", started.Add(-time.Hour), started.Add(4 * time.Minute), 4 * time.Minute},
		{"stepped back but after the start", started.Add(time.Minute), started.Add(time.Minute), 4 * time.Minute},
		{"stepped forward", started.Add(time.Hour), started.Add(time.Hour), 4 * time.Minute},
	} {
		got := cliFinishTime(started, tc.finished, tc.ran)
		if !got.Equal(tc.want) || !validCaptureTiming(started, got) {
			t.Fatalf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}
