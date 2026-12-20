package instancehealth

import (
	"testing"
	"time"
)

func TestHealthAgeTextDistinguishesFutureRetainedTimestamp(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, stamp, want string }{
		{"missing", "", "never"},
		{"invalid", "not a timestamp", "at an unknown time"},
		{"same instant with offset", "2026-12-20T13:00:00+01:00", "less than an hour ago"},
		{"future by one nanosecond", now.Add(time.Nanosecond).Format(time.RFC3339Nano), "at a time ahead of the controller clock"},
		{"past within hour", now.Add(-time.Minute).Format(time.RFC3339Nano), "less than an hour ago"},
		{"past two days", now.Add(-48 * time.Hour).Format(time.RFC3339Nano), "2 days ago"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ago(now, tc.stamp); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
