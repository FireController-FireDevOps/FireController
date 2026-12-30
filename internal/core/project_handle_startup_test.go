package core

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestOpenRefusesUnstampedProjectHandlesAndPreservesNamespace(t *testing.T) {
	for _, tc := range []struct{ name, ddl string }{
		{"vacant namespace", ""},
		{"occupied by table", "CREATE TABLE project_handles(synthetic TEXT)"},
		{"occupied by index", "CREATE INDEX project_handles ON projects(name)"},
		{"occupied by view", "CREATE VIEW project_handles AS SELECT name FROM projects"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private")
			ctx := t.Context()
			store, err := Open(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			dbURL := databaseURL(filepath.Join(dir, "firecontroller.sqlite"))
			dbURL.RawQuery = "mode=ro"
			type namespace struct {
				ObjectType, DDL sql.NullString
				StampCount      int
			}
			readNamespace := func(db *sql.DB) (snapshot namespace) {
				t.Helper()
				if err := db.QueryRowContext(ctx, `SELECT
					(SELECT type FROM sqlite_schema WHERE name='project_handles'),
					(SELECT sql FROM sqlite_schema WHERE name='project_handles'),
					(SELECT count(*) FROM metadata WHERE key='schema:project_handles')`).Scan(
					&snapshot.ObjectType, &snapshot.DDL, &snapshot.StampCount); err != nil {
					t.Fatal(err)
				}
				return snapshot
			}
			defer store.Close()
			if _, err := store.DB().ExecContext(ctx, `DELETE FROM metadata WHERE key='schema:project_handles'; DROP TABLE project_handles;`); err != nil {
				t.Fatal(err)
			}
			if tc.ddl != "" {
				if _, err := store.DB().ExecContext(ctx, tc.ddl); err != nil {
					t.Fatal(err)
				}
			}
			before := readNamespace(store.DB())
			if before.StampCount != 0 || before.ObjectType.Valid != (tc.ddl != "") {
				t.Fatalf("invalid synthetic namespace: %+v", before)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(ctx, dir)
			if reopened != nil {
				reopened.Close()
				t.Fatal("Open returned a store without the required stamp")
			}
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != "schema_unsupported" {
				t.Fatalf("Open error = %v; want schema_unsupported", err)
			}
			reader, err := sql.Open("sqlite", dbURL.String())
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			if after := readNamespace(reader); !reflect.DeepEqual(before, after) {
				t.Fatalf("refused Open changed namespace: before=%+v after=%+v", before, after)
			}
		})
	}
}
