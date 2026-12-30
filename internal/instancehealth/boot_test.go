package instancehealth_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

// A crash loop that ended hours ago stayed red on every page for a day
// (24 Dec 2026).
func TestEndedCrashLoopIsNoLongerCritical(t *testing.T) {
	f := setup(t)
	f.route()
	start := time.Now().UTC()
	now := start
	for i := range 4 {
		now = start.Add(time.Duration(i) * time.Minute)
		boot, err := instancehealth.RecordBoot(t.Context(), f.store, now, instancehealth.BootServing)
		if err != nil {
			t.Fatal(err)
		}
		if err := boot.ReportPrevious(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	last := now
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}, Now: func() time.Time { return now }})
	for _, step := range []struct {
		after    time.Duration
		key      string
		severity string
	}{{50 * time.Minute, "unclean_restart/open", "critical"}, {61 * time.Minute, "unclean_restart/open", "warning"}, {25 * time.Hour, "unclean_restart/resolved", "warning"}} {
		now = last.Add(step.after)
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := issues(t, f.store)[step.key]; got.Severity != step.severity {
			t.Fatal(step, got)
		}
	}
}
