package jobs

import (
	"database/sql"
	"testing"
	"time"
)

func TestHostWakeFreshEventExactFractionalCutoff(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const second = "2026-12-01T12:00:00"
	for _, tc := range []struct {
		name, createdAt, cutoff string
		fresh                   bool
	}{
		{"shorter earlier fraction", ".5Z", ".51Z", false},
		{"longer later fraction", ".51Z", ".5Z", true},
		{"exact lower bound", ".5Z", ".5Z", true},
		{"last nanosecond before cutoff", ".500000001Z", ".500000002Z", false},
		{"first nanosecond after cutoff", ".500000002Z", ".500000001Z", true},
		{"whole second at cutoff", "Z", "Z", true},
		{"whole second before fractional cutoff", "Z", ".000000001Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cutoff, err := time.Parse(time.RFC3339Nano, second+tc.cutoff)
			if err != nil {
				t.Fatal(err)
			}
			now := cutoff.Add(7 * 24 * time.Hour).In(time.FixedZone("fixture", 13*60*60))
			var fresh bool
			err = db.QueryRowContext(t.Context(), `SELECT `+hostWakeFreshEvent+` FROM (SELECT ? AS created_at) e`,
				hostWakeCutoff(now), second+tc.createdAt).Scan(&fresh)
			if err != nil || fresh != tc.fresh {
				t.Fatalf("created=%s cutoff=%s fresh=%t want=%t err=%v", tc.createdAt, tc.cutoff, fresh, tc.fresh, err)
			}
		})
	}
}
