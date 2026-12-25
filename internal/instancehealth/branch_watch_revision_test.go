package instancehealth_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestWatchedBranchRemoveReaddRefusesObservationFromOldSelection(t *testing.T) {
	f := setup(t)
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	replace := func(expected int64, branches []string) {
		t.Helper()
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := core.ReplaceWatchedBranches(ctx, tx, f.home, "test", expected, branches, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	replace(0, []string{"develop"})
	provider := &branchFixture{head: strings.Repeat("a", 40), red: true}
	changed := false
	m := instancehealth.New(f.store, instancehealth.Config{
		Now: func() time.Time { return now },
		BranchCI: func(_ context.Context, _ string) instancehealth.BranchCIReader {
			if !changed {
				changed = true
				replace(1, []string{})
				replace(2, []string{"develop"})
			}
			return provider
		},
	})
	check := func(want int) {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		var got int
		if err := f.store.DB().QueryRow("SELECT COUNT(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open' AND subject=?", f.home+" develop").Scan(&got); err != nil || got != want {
			t.Fatalf("open watched branch issues=%d, want %d, err=%v", got, want, err)
		}
	}
	check(0)
	var stale string
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT value FROM metadata WHERE key=?", "instance_health:branch_ci:"+f.home+" develop").Scan(&stale); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old watch wrote branch CI state %q, err=%v", stale, err)
	}
	if !changed || provider.readHeads == 0 {
		t.Fatal("old observation was not exercised")
	}
	check(1)
}
