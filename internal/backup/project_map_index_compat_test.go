package backup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
)

func TestProjectMapBackupReservesEditorialIndexName(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	if err := projectmap.EnsureSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	bundle := restoreBundle(t, f)
	if _, err := Inspect(ctx, bundle.Path); err != nil {
		t.Fatal("canonical current index should inspect", err)
	}
	if _, err := Restore(ctx, bundle.Path, filepath.Join(t.TempDir(), "valid")); err != nil {
		t.Fatal("canonical current index should restore", err)
	}
	mutateBundleSQL(t, bundle.Path, `DROP INDEX project_map_entries_editorial_order; CREATE INDEX Project_Map_Entries_Editorial_Order ON metadata(key)`)
	_, err := Inspect(ctx, bundle.Path)
	backupCode(t, err, "backup_invalid")
	dest := filepath.Join(t.TempDir(), "invalid")
	_, err = Restore(ctx, bundle.Path, dest)
	backupCode(t, err, "backup_invalid")
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("invalid restore created its destination: %v", err)
	}
}
