package client

import "testing"

func TestReviewRouteChronology(t *testing.T) {
	const first = "2026-12-11T12:00:00Z"
	const middle = "2026-12-12T12:00:00Z"
	const last = "2026-12-13T12:00:00Z"
	for _, tc := range []struct {
		name, created, updated, decided, fixed string
		want                                   bool
	}{
		{"empty optional", first, last, "", "", true},
		{"same instant", middle, middle, middle, middle, true},
		{"ordered", first, last, middle, last, true},
		{"reversed interval", last, first, "", "", false},
		{"decision before interval", middle, last, first, "", false},
		{"fix after interval", first, middle, first, last, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := validRouteChronology(tc.created, tc.updated, tc.decided, tc.fixed); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
