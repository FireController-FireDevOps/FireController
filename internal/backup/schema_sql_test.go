package backup

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// storedSchemaSQL returns the definition a database stores for one object, so
// a test can remove a trigger, damage a row and put the same trigger back.
func storedSchemaSQL(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var definition string
	if err := db.QueryRow(`SELECT sql FROM sqlite_schema WHERE name=?`, name).Scan(&definition); err != nil {
		t.Fatal("missing stored definition", name, err)
	}
	return definition
}

// Startup and every backup step accept only the schema a new database gets.
// The domain tests cover rows; this covers the layout for all of them.
func TestBackupAndStartupRefuseAnyChangedSchema(t *testing.T) {
	f := newRestoreFixture(t)
	bundle := restoreBundle(t, f)
	for name, change := range map[string]string{
		"missing table":      `DROP TABLE job_visitors`,
		"extra table":        `CREATE TABLE unexpected(id TEXT)`,
		"extra column":       `ALTER TABLE jobs ADD COLUMN unexpected TEXT`,
		"missing index":      `DROP INDEX workers_project_name`,
		"extra index":        `CREATE INDEX unexpected ON jobs(title)`,
		"extra unique index": `CREATE UNIQUE INDEX unexpected ON jobs(id)`,
		"changed index":      `DROP INDEX workers_project_name; CREATE INDEX workers_project_name ON workers(name,project_id)`,
		"missing trigger":    `DROP TRIGGER active_worker_display_retire`,
		"extra trigger":      `CREATE TRIGGER unexpected AFTER INSERT ON jobs BEGIN SELECT 1; END`,
		"extra view":         `CREATE VIEW unexpected AS SELECT id FROM jobs`,
		"missing stamp":      `DELETE FROM metadata WHERE key='schema:reviews'`,
		"newer stamp":        `UPDATE metadata SET value='999' WHERE key='schema:reviews'`,
		"unknown stamp":      `INSERT INTO metadata(key,value) VALUES('schema:unexpected','1')`,
		"older base version": `PRAGMA user_version=6`,
	} {
		t.Run(name, func(t *testing.T) {
			changed := cloneSealedBackupFixture(t, bundle)
			mutateBundleSQL(t, changed.Path, change)
			_, err := Inspect(t.Context(), changed.Path)
			backupCode(t, err, "backup_invalid")
			target := filepath.Join(t.TempDir(), "refused")
			_, err = Restore(t.Context(), changed.Path, target)
			backupCode(t, err, "backup_invalid")
			if _, err := os.Lstat(target); !os.IsNotExist(err) {
				t.Fatal("a refused backup left files behind", err)
			}
			db, err := openSnapshot(t.Context(), filepath.Join(changed.Path, "firecontroller.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := validateCatalog(t.Context(), db); err == nil {
				t.Fatal("startup accepted the changed schema")
			}
		})
	}
}
