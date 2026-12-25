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

func TestProjectMapBackupRejectsExtraImportItemUniqueness(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		invalid    bool
	}{
		{"nonunique lookup", "INDEX", false},
		{"cross-project uniqueness", "UNIQUE INDEX", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRestoreFixture(t)
			ctx := t.Context()
			if err := projectmap.EnsureSchema(ctx, f.store); err != nil {
				t.Fatal(err)
			}
			bundle := restoreBundle(t, f)
			mutateBundleSQL(t, bundle.Path, "CREATE "+tc.kind+" extra_item_constraint ON project_map_import_items(source_key,item_key)")
			dest := filepath.Join(t.TempDir(), "restored")
			_, inspectErr := Inspect(ctx, bundle.Path)
			_, restoreErr := Restore(ctx, bundle.Path, dest)
			if tc.invalid {
				backupCode(t, inspectErr, "backup_invalid")
				backupCode(t, restoreErr, "backup_invalid")
				if _, err := os.Stat(dest); !os.IsNotExist(err) {
					t.Fatalf("invalid restore created its destination: %v", err)
				}
			} else if inspectErr != nil || restoreErr != nil {
				t.Fatalf("compatible extra lookup refused: inspect=%v restore=%v", inspectErr, restoreErr)
			}
		})
	}
}
