package backup

import (
	"path/filepath"
	"testing"
)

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
