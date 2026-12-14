package main

import "testing"

func TestAppServerFrameFitsRemainingMessageCapacity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		buffered int
		frame    uint64
		want     bool
	}{
		{"empty", 0, 0, true},
		{"inclusive message limit", 0, maxAppServerMessageBytes, true},
		{"inclusive remaining capacity", 1024, maxAppServerMessageBytes - 1024, true},
		{"above remaining capacity", 1024, maxAppServerMessageBytes - 1023, false},
		{"empty continuation at capacity", maxAppServerMessageBytes, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := appServerFrameFits(tc.buffered, tc.frame); got != tc.want {
				t.Fatalf("fits=%t, want %t", got, tc.want)
			}
		})
	}
}
