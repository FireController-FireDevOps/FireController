package backup

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestJobReadyIndexBackupAndRestorePreserveFormat(t *testing.T) {
	for _, prior := range []bool{false, true} {
		name := "current"
		if prior {
			name = "predecessor"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			store, dir := historyInventoryFixture(t)
			if prior {
				if _, err := store.DB().Exec(`DROP INDEX events_job_ready_resource_sequence;
 DELETE FROM metadata WHERE key='schema:event_job_ready_index'`); err != nil {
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
			if err := core.ValidateEventJobReadyIndex(ctx, db, !prior); err != nil {
				t.Fatal(err)
			}
			if err := core.ValidateEventJobReadyIndex(ctx, store.DB(), !prior); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestJobReadyIndexBackupRejectsWrongDefinition(t *testing.T) {
	ctx := t.Context()
	store, dir := historyInventoryFixture(t)
	bundle, err := Create(ctx, store, dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	mutateBundleSQL(t, bundle.Path, `DROP INDEX events_job_ready_resource_sequence;
 CREATE INDEX events_job_ready_resource_sequence ON events(project_id,sequence) WHERE event_type='job.ready'`)
	_, err = Inspect(ctx, bundle.Path)
	backupCode(t, err, "backup_invalid")
}
