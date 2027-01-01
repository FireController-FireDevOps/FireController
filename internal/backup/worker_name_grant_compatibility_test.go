package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInventoryWorkerNamesFollowDestinationCollation(t *testing.T) {
	f := newRestoreFixture(t)
	bundle := restoreBundle(t, f)
	mutateBundleSQL(t, bundle.Path, `UPDATE workers SET name='Gameplay';
		INSERT INTO workers VALUES(?,'worker-case-variant','gameplay');`, f.project)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "inactive")
	restored, err := Restore(t.Context(), bundle.Path, dest)
	if err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(t.TempDir(), "activation.token")
	if err := os.WriteFile(token, []byte("synthetic-backup-worker-migration-token-1234567890"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Activate(t.Context(), dest, ActivationRequest{ExpectedInstanceID: restored.InstanceID, FencedPredecessorID: restored.SourceInstanceID, AdminTokenFile: token}); err != nil {
		t.Fatal(err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(dest, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var original, variant string
	if err := db.QueryRow(`SELECT name FROM workers WHERE project_id=? AND id=?`, f.project, f.worker).Scan(&original); err != nil || original != "Gameplay" {
		t.Fatalf("original name = %q, %v", original, err)
	}
	if err := db.QueryRow(`SELECT name FROM workers WHERE project_id=? AND id='worker-case-variant'`, f.project).Scan(&variant); err != nil || variant != "gameplay" {
		t.Fatalf("case variant = %q, %v", variant, err)
	}
}
