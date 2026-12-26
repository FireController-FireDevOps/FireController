package reviewexec

import (
	"testing"
	"time"
)

// Only CLI reviews got the longer time: a stuck Hosted post holds a slot.
func TestDispatchLimitKeepsHostedAtTwentyMinutes(t *testing.T) {
	for _, c := range []struct {
		channel      string
		budget, want time.Duration
	}{
		{"cli", 40 * time.Minute, 40 * time.Minute},
		{"hosted", 40 * time.Minute, 20 * time.Minute},
		{"hosted", 5 * time.Minute, 5 * time.Minute},
	} {
		if got := dispatchLimit(c.channel, c.budget); got != c.want {
			t.Fatal(c.channel, c.budget, got)
		}
	}
}
