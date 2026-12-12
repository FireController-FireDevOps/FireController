package reviews

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
)

type historyMigrationWire struct {
	Status int
	Header http.Header
	Body   string
}

func historyMigrationRead(t *testing.T, f *apiFixture, route string) historyMigrationWire {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+f.project+"/reviews"+route, nil)
	req.Header.Set("Authorization", "Bearer "+f.readToken)
	out := httptest.NewRecorder()
	out.Header().Set("X-Request-ID", "retained-wire-proof")
	f.mux.ServeHTTP(out, req)
	return historyMigrationWire{out.Code, out.Header().Clone(), out.Body.String()}
}

// SQL and data fingerprints use actual persisted rows, not a reconstructed
// response. Comparing them on failure catches partially renamed/dropped tables,
// metadata advancement, data cascades and leaked temporary assertion objects.
func historyMigrationDatabaseDigest(t *testing.T, f *apiFixture) [32]byte {
	t.Helper()
	h := sha256.New()
	rows, err := f.store.DB().QueryContext(t.Context(), `SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY type,name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var kind, name, table string
		var ddl sql.NullString
		if err := rows.Scan(&kind, &name, &table, &ddl); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		encoded, _ := json.Marshal([]any{kind, name, table, ddl})
		h.Write(encoded)
		if kind == "table" && !strings.HasPrefix(name, "sqlite_") {
			tables = append(tables, name)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(tables)
	for _, table := range tables {
		order := "rowid"
		var withoutRowID bool
		if err := f.store.DB().QueryRowContext(t.Context(), `SELECT wr FROM pragma_table_list WHERE schema='main' AND name=?`, table).Scan(&withoutRowID); err != nil {
			t.Fatal(err)
		}
		if withoutRowID {
			keys, err := f.store.DB().QueryContext(t.Context(), `SELECT name FROM pragma_table_info(?) WHERE pk>0 ORDER BY pk`, table)
			if err != nil {
				t.Fatal(err)
			}
			var columns []string
			for keys.Next() {
				var key string
				if err := keys.Scan(&key); err != nil {
					keys.Close()
					t.Fatal(err)
				}
				columns = append(columns, `"`+strings.ReplaceAll(key, `"`, `""`)+`"`)
			}
			err = keys.Err()
			keys.Close()
			if err != nil {
				t.Fatal(err)
			}
			if len(columns) == 0 {
				t.Fatal("WITHOUT ROWID table has no primary key", table)
			}
			order = strings.Join(columns, ",")
		}
		rows, err := f.store.DB().QueryContext(t.Context(), `SELECT * FROM "`+strings.ReplaceAll(table, `"`, `""`)+`" ORDER BY `+order)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		h.Write([]byte(table))
		for rows.Next() {
			values, targets := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				targets[i] = &values[i]
			}
			if err := rows.Scan(targets...); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			encoded, err := json.Marshal(values)
			if err != nil {
				rows.Close()
				t.Fatal(err)
			}
			h.Write(encoded)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	return digest
}
func TestCurrentStartupRejectsExistingHistoryReferenceCorruption(t *testing.T) {
	f := newAPIFixture(t)
	f.observe(t, reviewRequest(0, []PullInput{nativePull(7)}), "current-history-reference")
	if _, err := f.store.DB().ExecContext(t.Context(), `DELETE FROM review_current_pulls WHERE project_id=?`, f.project); err != nil {
		t.Fatal(err)
	}
	before := historyMigrationDatabaseDigest(t, f)
	if err := EnsureSchema(t.Context(), f.store); err == nil {
		t.Fatal("startup accepted incomplete current history references")
	}
	if after := historyMigrationDatabaseDigest(t, f); after != before {
		t.Fatal("failed startup modified schema or history")
	}
}

func historyMigrationExec(t *testing.T, tx *sql.Tx, statement string, args ...any) {
	t.Helper()
	if _, err := tx.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatalf("fixture SQL: %v\n%s", err, statement)
	}
}
