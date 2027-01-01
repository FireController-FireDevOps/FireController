package backup

import (
	"database/sql"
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
