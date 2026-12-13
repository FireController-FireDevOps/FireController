package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectManagementBackupRejectsResealedAuthorityCorruption(t *testing.T) {
	for _, statement := range []string{
		`PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql=sql || replace(hex(zeroblob(8192)),'0',' ') WHERE name='grants'; PRAGMA writable_schema=OFF`,
		`DELETE FROM metadata WHERE key='schema:project_management'`,
		`PRAGMA ignore_check_constraints=ON; UPDATE grants SET can_manage=0.5; PRAGMA ignore_check_constraints=OFF`,
		`PRAGMA foreign_keys=OFF; UPDATE grants SET credential_id='missing'; PRAGMA foreign_keys=ON`,
	} {
		t.Run(statement, func(t *testing.T) {
			f := newRestoreFixture(t)
			bundle := restoreBundle(t, f)
			mutateBundleSQL(t, bundle.Path, statement)
			_, err := Inspect(t.Context(), bundle.Path)
			backupCode(t, err, "backup_invalid")
			dest := filepath.Join(t.TempDir(), "must-not-exist")
			_, err = Restore(t.Context(), bundle.Path, dest)
			backupCode(t, err, "backup_invalid")
			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatal("target written before validation", err)
			}
		})
	}
}

func TestProjectManagementCurrentBundleRestoresInactive(t *testing.T) {
	f := newRestoreFixture(t)
	bundle := restoreBundle(t, f)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "restored")
	record, err := Restore(t.Context(), bundle.Path, dir)
	if err != nil || record.State != "inactive" {
		t.Fatal("restore must stay inactive", record.State, err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var live, domains int
	if err := db.QueryRow(`SELECT count(*) FROM credentials WHERE revoked=0`).Scan(&live); err != nil || live != 0 {
		t.Fatal("copied credentials remained active", live, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM metadata WHERE key IN ('schema:project_management','schema:worker_retirements') AND value='1'`).Scan(&domains); err != nil || domains != 2 {
		t.Fatal("restore changed the current administration domains", domains, err)
	}
}
