package backup

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every backup step accepts only the schema a new database gets.
// The domain tests cover rows; this covers the layout for all of them.
func TestBackupRefusesAnyChangedSchema(t *testing.T) {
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
		"missing trigger":    `DROP TRIGGER connector_binding_insert`,
		"extra trigger":      `CREATE TRIGGER unexpected AFTER INSERT ON jobs BEGIN SELECT 1; END`,
		"extra view":         `CREATE VIEW unexpected AS SELECT id FROM jobs`,
		"missing stamp":      `DELETE FROM metadata WHERE key='schema:reviews'`,
		"newer stamp":        `UPDATE metadata SET value='999' WHERE key='schema:reviews'`,
		"unknown stamp":      `INSERT INTO metadata(key,value) VALUES('schema:unexpected','1')`,
		"older base version": `PRAGMA user_version=6`,
	} {
		t.Run(name, func(t *testing.T) {
			changed := bundleCopy(t, bundle)
			mutateBundleSQL(t, changed.Path, change)
			_, err := Inspect(t.Context(), changed.Path)
			backupCode(t, err, "backup_invalid")
			target := filepath.Join(t.TempDir(), "refused")
			_, err = Restore(t.Context(), changed.Path, target)
			backupCode(t, err, "backup_invalid")
			if _, err := os.Lstat(target); !os.IsNotExist(err) {
				t.Fatal("a refused backup left files behind", err)
			}
		})
	}
}

// Removing or changing any one object or version stamp refuses the database, so
// nothing in any package's tables, indexes, triggers or views can differ unnoticed.
func TestBackupRefusesEveryMissingOrChangedObject(t *testing.T) {
	f := newRestoreFixture(t)
	changes := map[string]string{}
	rows, err := f.store.DB().Query(`SELECT type,name,tbl_name,sql FROM sqlite_schema WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, name, table, definition string
		if err := rows.Scan(&kind, &name, &table, &definition); err != nil {
			t.Fatal(err)
		}
		drop := "DROP " + kind + " " + name
		changes["without "+kind+" "+name] = drop
		switch kind {
		case "table":
			changes["with an extra column in "+name] = "ALTER TABLE " + name + " ADD COLUMN unexpected TEXT"
			if strings.Contains(definition, "NOT NULL") {
				changes["with empty values allowed in "+name] = "UPDATE sqlite_schema SET sql=replace(sql,'NOT NULL','') WHERE name='" + name + "'"
			}
			if strings.Contains(definition, "CHECK") {
				changes["without the value checks in "+name] = "UPDATE sqlite_schema SET sql=replace(sql,'CHECK','DEFAULT') WHERE name='" + name + "'"
			}
			changes["with an extra trigger on "+name] = "CREATE TRIGGER unexpected AFTER DELETE ON " + name + " BEGIN SELECT 1; END"
			changes["with an extra unique index on "+name] = "CREATE UNIQUE INDEX unexpected ON " + name + "(length('x')) WHERE 0"
		case "index":
			changes["with a changed index "+name] = drop + "; CREATE INDEX " + name + " ON " + table + "(length('x'))"
		case "trigger":
			changes["with a changed trigger "+name] = drop + "; CREATE TRIGGER " + name + " AFTER DELETE ON jobs BEGIN SELECT 1; END"
		case "view":
			changes["with a changed view "+name] = drop + "; CREATE VIEW " + name + " AS SELECT 1 AS id"
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	stamps, err := f.store.DB().Query(`SELECT key FROM metadata WHERE key LIKE 'schema:%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer stamps.Close()
	for stamps.Next() {
		var key string
		if err := stamps.Scan(&key); err != nil {
			t.Fatal(err)
		}
		changes["without stamp "+key] = "DELETE FROM metadata WHERE key='" + key + "'"
	}
	if err := stamps.Err(); err != nil {
		t.Fatal(err)
	}
	if len(changes) < 800 {
		t.Fatal("the fixture has too few objects to prove anything", len(changes))
	}
	path := filepath.Join(restoreBundle(t, f).Path, "firecontroller.sqlite")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "copy.sqlite")
	if err := os.WriteFile(copied, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+copied+"?_pragma=foreign_keys(0)&_pragma=writable_schema(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	check := func(t *testing.T, change string) error {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(change); err != nil {
			t.Fatal(change, err)
		}
		_, err = validateSchema(t.Context(), tx, false)
		return err
	}
	if err := check(t, "SELECT 1"); err != nil {
		t.Fatal("the unchanged schema was refused", err)
	}
	// Older backups lack these two, and startup builds them.
	delete(changes, "without index inbox_forwarded_delivery")
	delete(changes, "without table named_ci_watches")
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			backupCode(t, check(t, change), "backup_invalid")
		})
	}
}
