package reviewexec

import (
	"database/sql"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Exercise the exact SQLite tuple used by both the history read and the prune
// query against the Go parser used by snapshot validation, without a store.
func TestDecisionHistoryTimeKeyMatchesRetainedParser(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, raw := range []string{
		"2026-11-01T12:00:00Z",
		"2026-11-01T12:00:00.099999999Z",
		"2026-11-01T13:00:00.1+01:00",
		"2026-11-02T3:59:00,100000001+15:59",
		"2026-11-02T11:59:00.099999999+23:59",
		"2026-11-02T13:00:00.100000000999+24:60",
		"2026-10-31T11:00:00.100000001-24:60",
		"2026-11-01T11:00:00+00:60",
		"2026-11-01T0:00:00,1-00:00",
		"0000-01-01T00:00:00+24:00",
		"9999-12-31T23:59:59.999999999-24:00",
		"2026-11-01T12:00:00.123456789012345678901234567890Z",
		"2026-11-02T3:59:00,100000001234567890123456+15:59",
		"2026-10-31T11:00:00.100000001234567890-24:60",
	} {
		t.Run(raw, func(t *testing.T) {
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				t.Fatal(err)
			}
			for _, delta := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
				cutoff := parsed.Add(delta)
				row := db.QueryRowContext(t.Context(), `WITH retained(last_seen_at) AS (VALUES (?))
					SELECT last_seen_at, `+decisionSnapshotTimestamp("last_seen_at")+`, `+decisionTimeKey+`>=(?,?), `+decisionTimeKey+`<(?,?) FROM retained`,
					raw, cutoff.Unix(), cutoff.Nanosecond(), cutoff.Unix(), cutoff.Nanosecond())
				var original, bounded string
				var visible, prunable bool
				if err := row.Scan(&original, &bounded, &visible, &prunable); err != nil {
					t.Fatal(err)
				}
				if original != raw || visible != !parsed.Before(cutoff) || prunable != parsed.Before(cutoff) {
					t.Fatalf("delta=%v: raw=%q, visible=%v, prunable=%v", delta, original, visible, prunable)
				}
				boundedTime, err := time.Parse(time.RFC3339Nano, bounded)
				if err != nil || len(bounded) > 35 || !boundedTime.Equal(parsed) {
					t.Fatalf("bounded=%q, raw=%q, err=%v", bounded, raw, err)
				}
			}
		})
	}
}
