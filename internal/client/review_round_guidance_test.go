package client

import (
	"strings"
	"testing"
)

func TestAgentReviewRoundsDisplayGuidanceRespectsIndependentStops(t *testing.T) {
	for _, tc := range []struct {
		name      string
		closed    bool
		used      int64
		unbounded bool
		wantGrant bool
	}{
		{"clean streak only", false, 1, false, false},
		{"also closed", true, 1, false, true},
		{"also exhausted", false, 3, false, true},
		{"both stops", true, 3, false, true},
		{"unbounded count", false, 3, true, false},
		{"unbounded but closed", true, 3, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := ReviewRoundControl{
				Configured: true, Tapered: true, Dry: 2, Taper: 2,
				Closed: tc.closed, Used: tc.used, Maximum: 3, MaximumUnbounded: tc.unbounded,
			}
			view := input
			view.derive()
			raw := view
			raw.State, raw.StateDetail = "", ""
			if raw != input || view.State != RoundStateCleanStreakMet {
				t.Fatal("display changed retained state or counters", view)
			}
			if !strings.Contains(view.StateDetail, "Clean streak met (target 2") ||
				strings.Contains(view.StateDetail, "authorized grant") != tc.wantGrant ||
				strings.Contains(view.StateDetail, "raise the target") == tc.wantGrant {
				t.Fatal("misleading display detail", view.StateDetail)
			}
		})
	}
}
