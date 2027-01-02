package backup

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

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
