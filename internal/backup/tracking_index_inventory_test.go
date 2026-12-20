package backup

import (
	"errors"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/tracking"
)

func TestTrackingIndexInventory(t *testing.T) {
	store, _ := historyInventoryFixture(t)
	db := store.DB()
	ctx := t.Context()
	assertCurrent := func() {
		t.Helper()
		if _, err := validateSchema(ctx, db, false); err != nil {
			t.Fatalf("current tracking index inventory rejected: %v", err)
		}
	}
	assertCurrent()
	for _, stmt := range []string{
		"DROP INDEX tracking_milestones_order",
		"DROP INDEX tracking_milestones_state_order",
		"DROP INDEX tracking_item_links_pr_target",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := validateSchema(ctx, db, false); err == nil || errors.Is(err, ErrSnapshotSchemaOutdated) {
		t.Fatalf("current stamp with missing indexes must be invalid, not outdated: %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE metadata SET value='1' WHERE key='schema:project_tracking'"); err != nil {
		t.Fatal(err)
	}
	if _, err := validateSchema(ctx, db, false); !errors.Is(err, ErrSnapshotSchemaOutdated) {
		t.Fatalf("prior tracking version must be classified outdated: %v", err)
	}
	if err := tracking.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	assertCurrent()
}
