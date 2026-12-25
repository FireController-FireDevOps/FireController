package client

import "testing"

func TestPullObservationCITiming(t *testing.T) {
	const at = "2026-12-24T09:00:00Z"
	for _, tc := range []struct {
		timing *ReviewCITiming
		check  string
		ok     bool
	}{
		{nil, "", true},
		{&ReviewCITiming{QueuedAt: at}, "required", true},
		{&ReviewCITiming{StartedAt: at, TypicalSeconds: 600}, "holding", true},
		{&ReviewCITiming{StartedAt: at}, "", true},
		{&ReviewCITiming{}, "", false},
		{&ReviewCITiming{QueuedAt: at, StartedAt: at}, "", false},
		{&ReviewCITiming{QueuedAt: at, TypicalSeconds: 600}, "", false},
		{nil, "surprise", false},
	} {
		if got := validPullObservationHealth(&ReviewPullObservationHealth{State: "waiting", CITiming: tc.timing, CIReviewCheck: tc.check}); got != tc.ok {
			t.Errorf("%+v %q: %v", tc.timing, tc.check, got)
		}
	}
}
