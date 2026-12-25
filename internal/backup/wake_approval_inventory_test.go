package backup

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestWakeApprovalInventoryCurrentAndPredecessor(t *testing.T) {
	for _, prior := range []bool{false, true} {
		name := "current"
		if prior {
			name = "predecessor"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			store, dir := historyInventoryFixture(t)
			if err := jobs.EnsureSchema(ctx, store); err != nil {
				t.Fatal(err)
			}
			if prior {
				if _, err := store.DB().Exec(`DROP TABLE worker_host_wake_approvals;
 DELETE FROM metadata WHERE key='schema:worker_host_wake_approval'`); err != nil {
					t.Fatal(err)
				}
			}
			bundle, err := Create(ctx, store, dir, filepath.Join(t.TempDir(), "bundles"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Inspect(ctx, bundle.Path); err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(t.TempDir(), "inactive")
			result, err := Restore(ctx, bundle.Path, destination)
			if err != nil || result.State != "inactive" {
				t.Fatal(result, err)
			}
			db, err := openSnapshot(ctx, filepath.Join(destination, "firecontroller.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := jobs.ValidateWakeApprovalLayout(ctx, db, !prior); err != nil {
				t.Fatal(err)
			}
			if err := jobs.ValidateWakeApprovalLayout(ctx, store.DB(), !prior); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWakeApprovalInventoryWillNotAdoptUnstampedTable(t *testing.T) {
	ctx := t.Context()
	store, dir := historyInventoryFixture(t)
	if err := jobs.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	bundle, err := Create(ctx, store, dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	mutateBundleSQL(t, bundle.Path, `DELETE FROM metadata WHERE key='schema:worker_host_wake_approval'`)
	_, err = Inspect(ctx, bundle.Path)
	backupCode(t, err, "backup_invalid")
}
