package backup

import (
	"os"
	"path/filepath"
	"strings"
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

func TestInventoryProjectGrantsAllowEquivalentIdentifierCase(t *testing.T) {
	f := newRestoreFixture(t)
	bundle := restoreBundle(t, f)
	mutateBundleSQL(t, bundle.Path, `PRAGMA foreign_keys=OFF;
		CREATE TEMP TABLE predecessor_grants AS SELECT credential_id,project_id,can_read,can_write,can_manage FROM grants;
		DROP TABLE grants;
		CREATE TABLE "GRANTS"(CREDENTIAL_ID TEXT NOT NULL REFERENCES CREDENTIALS(ID),PROJECT_ID TEXT NOT NULL REFERENCES PROJECTS(ID),CAN_READ INTEGER NOT NULL CHECK(CAN_READ IN(0,1)),CAN_WRITE INTEGER NOT NULL CHECK(CAN_WRITE IN(0,1)),CAN_MANAGE INTEGER NOT NULL DEFAULT 0 CHECK(CAN_MANAGE IN(0,1) AND (CAN_MANAGE=0 OR (CAN_READ=1 AND CAN_WRITE=1))),PRIMARY KEY(CREDENTIAL_ID,PROJECT_ID));
		INSERT INTO grants SELECT * FROM predecessor_grants;`)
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
	var definition string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name='GRANTS' AND type='table'`).Scan(&definition); err != nil || !strings.HasPrefix(definition, `CREATE TABLE "GRANTS"(`) {
		t.Fatalf("restore did not preserve the supported table spelling: %v", err)
	}
	var grants, management int
	if err := db.QueryRow(`SELECT count(*), coalesce(sum(can_manage),0) FROM grants WHERE project_id=? AND can_read=1 AND can_write=1`, f.project).Scan(&grants, &management); err != nil || grants != 1 || management != 0 {
		t.Fatalf("restored explicit grant count=%d, management=%d, err=%v", grants, management, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := CreateFromDirectory(t.Context(), dest, filepath.Join(t.TempDir(), "migrated"))
	if err != nil {
		t.Fatal("backup refused the migrated uppercase GRANTS layout", err)
	}
	if _, err := Inspect(t.Context(), migrated.Path); err != nil {
		t.Fatal("inspection refused the migrated uppercase GRANTS layout", err)
	}
}
