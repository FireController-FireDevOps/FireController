package backup

import "testing"

func TestWorkerDisplayOrderInventoryRequiresItsOwnerStamp(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if versions, err := validateSchema(ctx, tx, false); err != nil || versions["worker_display_order"] != 1 {
		t.Fatalf("current stamped index rejected: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE key='schema:worker_display_order'`); err != nil {
		t.Fatal(err)
	}
	// This is a catalog-only probe of otherwise identical current DDL. Do not
	// open a daemon, publish a bundle, or mutate persisted fixture state.
	_, err = validateSchema(ctx, tx, false)
	backupCode(t, err, "backup_invalid")
	if _, err := tx.ExecContext(ctx, `DROP INDEX workers_project_display_name`); err != nil {
		t.Fatal(err)
	}
	if versions, err := validateSchema(ctx, tx, false); err != nil || versions["worker_display_order"] != 0 {
		t.Fatalf("optional absence rejected: %v", err)
	}
}
