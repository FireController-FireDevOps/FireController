package core

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCurrentSchemaKeepsInBudgetUTF16CatalogDefinitions(t *testing.T) {
	for _, encoding := range []string{"UTF-16le", "UTF-16be"} {
		t.Run(encoding, func(t *testing.T) {
			ctx := t.Context()
			dir := filepath.Join(t.TempDir(), "private")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "firecontroller.sqlite")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			uri := databaseURL(path)
			db, err := sql.Open("sqlite", uri.String())
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.ExecContext(ctx, "PRAGMA encoding='"+encoding+"'; PRAGMA auto_vacuum=INCREMENTAL; CREATE TABLE fixture_encoding(x); DROP TABLE fixture_encoding"); err != nil {
				db.Close()
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			store, err := Open(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			comment := "/*" + strings.Repeat("雪", 6000) + "*/"
			definitions := make(map[string]string, 5)
			for _, table := range []struct{ name, ddl string }{
				{"grants", projectManageGrantsTableV1},
				{"receipts", receiptCurrentTable},
			} {
				formatted := strings.Replace(table.ddl, "(", "("+comment, 1)
				if _, err = store.DB().ExecContext(ctx, "DROP TABLE "+table.name+"; "+formatted); err != nil {
					t.Fatal(err)
				}
				var stored int
				var definition string
				if err = store.DB().QueryRowContext(ctx, `SELECT length(CAST(sql AS BLOB)),sql FROM sqlite_schema WHERE name=?`, table.name).Scan(&stored, &definition); err != nil ||
					definition != formatted || stored > 16384 || len(definition) <= 16384 {
					t.Fatal("fixture does not distinguish stored/decoded bounds", table.name, stored, len(definition), err)
				}
				definitions[table.name] = definition
			}
			for _, collation := range []string{"binary", "nocase", "rtrim"} {
				name := "receipt_lookup_" + collation
				ddl := "CREATE INDEX " + name + " ON receipts(created_at COLLATE " + collation + ")"
				if _, err := store.DB().ExecContext(ctx, ddl); err != nil {
					t.Fatal(err)
				}
				definitions[name] = ddl
			}
			if err = store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(ctx, dir)
			if err != nil {
				t.Fatal("current startup refused in-budget SQLite definitions", err)
			}
			defer reopened.Close()
			for name, want := range definitions {
				var got string
				if err := reopened.DB().QueryRowContext(ctx, `SELECT sql FROM sqlite_schema WHERE name=?`, name).Scan(&got); err != nil || got != want {
					t.Fatalf("startup did not preserve the exact definition of %s: %v", name, err)
				}
			}
			if err = ValidateProjectGrantsDefinition(ctx, reopened.DB()); err != nil {
				t.Fatal(err)
			}
			if err = ValidateRetainedReceiptSchema(ctx, reopened.DB()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRetainedProjectBareColumnByteCountsKeepOrdinaryUTF16Chunks(t *testing.T) {
	for _, encoding := range []string{"UTF-16le", "UTF-16be"} {
		t.Run(encoding, func(t *testing.T) {
			ctx := t.Context()
			uri := databaseURL(filepath.Join(t.TempDir(), "handles.sqlite"))
			db, err := sql.Open("sqlite", uri.String())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err = db.ExecContext(ctx, "PRAGMA encoding='"+encoding+"'; CREATE TABLE projects(id TEXT PRIMARY KEY,name TEXT)"); err != nil {
				t.Fatal(err)
			}
			// Put the high surrogate in the last code unit of the first chunk.
			id := "One" + strings.Repeat(" ", 2043) + "雪🔥 Branch"
			if _, err = db.ExecContext(ctx, `INSERT INTO projects VALUES(?,'Seed project')`, id); err != nil {
				t.Fatal(err)
			}
			var stored, metadata int
			if err = db.QueryRowContext(ctx, `SELECT length(CAST(id AS BLOB)),octet_length(id) FROM projects`).Scan(&stored, &metadata); err != nil || stored != metadata || stored <= projectHandleChunkBytes {
				t.Fatal("fixture did not exercise equivalent wide byte counts", stored, metadata, err)
			}
			// Fill exactly one batch with ordinary keys after the wide one.
			// If the continuation skips any row the short page ends before
			// the validator can emit a further seek from the last key.
			for i := 0; i < projectHandleIDScanBatchSize-1; i++ {
				if _, err := db.ExecContext(ctx, `INSERT INTO projects VALUES(?,'Ordinary project')`,
					fmt.Sprintf("next-%04d", i)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO projects VALUES(?,'Successor')`, ordinaryUTF16ProjectID); err != nil {
				t.Fatal(err)
			}
			reader := &retainedProjectContinuationReader{DB: db}
			order := retainedProjectByteOrder(encoding)
			if valid, err := validateRetainedUTF16ProjectIDs(ctx, reader, order); err != nil || !valid || reader.lastSeek != ordinaryUTF16ProjectID {
				t.Fatal("ordinary project validation did not resume after the wide key", valid, reader.lastSeek, err)
			}
		})
	}
}

// Witness a read after the wide-key chunk scan without relying on SQLite's
// plan or manufacturing invalid retained identities.
type retainedProjectContinuationReader struct {
	*sql.DB
	wideRead bool
	lastSeek string
}

func (r *retainedProjectContinuationReader) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if r.wideRead && strings.Contains(query, "WHERE p.id>?") && len(args) == 4 {
		r.lastSeek, _ = args[2].(string)
	}
	if strings.Contains(query, "WITH RECURSIVE offsets") {
		r.wideRead = true
	}
	return r.DB.QueryContext(ctx, query, args...)
}
