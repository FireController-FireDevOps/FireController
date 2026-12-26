package backup

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestBackupNamesTheReleaseThatCanRestoreIt(t *testing.T) {
	store, dir := historyInventoryFixture(t)
	commit := strings.Repeat("ab12", 10)
	if err := store.RecordRelease(t.Context(), commit); err != nil {
		t.Fatal(err)
	}
	created, err := Create(t.Context(), store, dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Inspect(t.Context(), created.Path); err != nil {
		t.Fatal("recording a release made the backup invalid", err)
	}
	const older = `UPDATE metadata SET value='1' WHERE key='schema:jobs'`
	for _, test := range []struct{ change, want string }{
		{older, "Restore it with the release that wrote it, " + commit + "."},
		{older + `; DELETE FROM metadata WHERE key='release'`, "It does not name the release"},
		{older + `; UPDATE metadata SET value='not a commit' WHERE key='release'`, "It does not name the release"},
	} {
		_, err = Inspect(t.Context(), restoreModifiedBundle(t, created, test.change))
		backupCode(t, err, "backup_invalid")
		if !errors.Is(err, ErrReleaseMismatch) || !strings.Contains(err.Error(), "jobs 1, here ") || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "not a commit") {
			t.Fatal(err)
		}
	}
	// A build that doesn't know its commit must not keep its predecessor's.
	if err = store.RecordRelease(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	var left int
	if err = store.DB().QueryRow(`SELECT count(*) FROM metadata WHERE key=?`, core.ReleaseKey).Scan(&left); err != nil || left != 0 {
		t.Fatal(left, err)
	}
}
