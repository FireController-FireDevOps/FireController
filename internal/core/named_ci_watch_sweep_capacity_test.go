package core

import (
	"database/sql"
	"testing"
	"time"
)

func TestNamedCIWatchSweepCapacityRespectsDeadlineAndExistingReservations(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	at := func(d time.Duration) sql.NullString {
		return sql.NullString{String: ReceiptTimestamp(now.Add(d)), Valid: true}
	}
	for _, c := range []struct {
		name     string
		ttl      time.Duration
		already  int
		earliest sql.NullString
		want     bool
	}{
		{"first minimum lifetime", 5 * time.Minute, 0, sql.NullString{}, true},
		{"second minimum lifetime", 5 * time.Minute, 1, at(time.Hour), true},
		{"minimum lifetime burst with enrollment contention", 5 * time.Minute, 2, at(time.Hour), false},
		{"fourth with old nominal headroom", 310 * time.Second, 3, at(time.Hour), false},
		{"fourth reaches expiry and is refused", 8 * time.Minute, 3, at(time.Hour), false},
		{"fourth watch with positive headroom", 8*time.Minute + time.Second, 3, at(time.Hour), true},
		{"earliest reservation reaches expiry and is refused", time.Hour, 3, at(8 * time.Minute), false},
		{"earliest reservation with positive headroom", time.Hour, 3, at(8*time.Minute + time.Second), true},
		{"long lifetime retains capacity", 3 * time.Hour, 63, at(3 * time.Hour), true},
		{"prior short reservation is protected", time.Hour, 4, at(5 * time.Minute), false},
		{"absent deadline is refused", time.Hour, 1, sql.NullString{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := namedCIWatchHasSweepCapacity(now, now.Add(c.ttl), c.already, c.earliest); got != c.want {
				t.Fatalf("capacity = %v; want %v", got, c.want)
			}
		})
	}
}
