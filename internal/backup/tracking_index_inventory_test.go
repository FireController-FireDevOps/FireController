package backup

import (
	"errors"
	"testing"
)

func TestTrackingIndexInventory(t *testing.T) {
	store, _ := historyInventoryFixture(t)
	db := store.DB()
	ctx := t.Context()
	if _, err := validateSchema(ctx, db, false); err != nil {
		t.Fatalf("current tracking index inventory rejected: %v", err)
	}
	for _, stmt := range []string{
		"DROP INDEX tracking_items_parent",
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
}
