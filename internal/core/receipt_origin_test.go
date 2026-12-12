package core

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestReceiptTimestampLexicalChronology(t *testing.T) {
	first := time.Date(2026, time.December, 1, 3, 4, 5, 0, time.FixedZone("offset", 3600))
	whole := ReceiptTimestamp(first)
	fraction := ReceiptTimestamp(first.Add(100 * time.Nanosecond))
	if whole != "2026-12-01T02:04:05.000000000Z" || fraction != "2026-12-01T02:04:05.000000100Z" || whole >= fraction {
		t.Fatalf("unexpected sortable receipt times: %q then %q", whole, fraction)
	}
}

func receiptRows(t *testing.T, db *sql.DB, query string) [][]string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	result := [][]string{}
	for rows.Next() {
		values := make([]string, len(columns))
		scan := make([]any, len(columns))
		for i := range values {
			scan[i] = &values[i]
		}
		if err := rows.Scan(scan...); err != nil {
			t.Fatal(err)
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func receiptCode(t *testing.T, err error, code string) {
	t.Helper()
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

// Start from genuine core mutations, then retain precisely the old supported
// receipt DDL. This avoids depending on the new schema to invent v1 row bytes.
func TestReceiptOriginCurrentAuthReplayConflictAndIndependentHistory(t *testing.T) {
	s, scope, _ := streamFixture(t)
	m := Mutation{Operation: "origin.probe", Target: "resource", Key: "same-key", Request: "original"}
	fingerprint, err := mutationFingerprint(scope, m)
	if err != nil {
		t.Fatal(err)
	}
	predecessor := NewID("instance")
	if _, err := s.DB().Exec(`INSERT INTO receipts(instance_id,principal_id,project_id,operation,target,key,fingerprint,response_json) VALUES(?,?,?,?,?,?,?,?)`, predecessor, scope.PrincipalID, scope.ProjectID, m.Operation, m.Target, m.Key, fingerprint, `{"id":"predecessor"}`); err != nil {
		t.Fatal(err)
	}
	prior := receiptRows(t, s.DB(), `SELECT * FROM receipts`)
	if body, found, err := s.Replay(t.Context(), scope, m); err != nil || found || body != nil {
		t.Fatal("predecessor receipt replayed as current", found, err)
	}
	calls := 0
	fn := func(ctx context.Context, tx *sql.Tx) (any, error) {
		calls++
		return map[string]string{"id": "current"}, AppendEvent(ctx, tx, scope, "origin.current", "resource", 1, nil)
	}
	body, err := s.Mutate(t.Context(), scope, m, fn)
	if err != nil || calls != 1 {
		t.Fatal("current key could not coexist", err)
	}
	if replay, err := s.Mutate(t.Context(), scope, m, fn); err != nil || string(replay) != string(body) || calls != 1 {
		t.Fatal("current exact replay repeated mutation", err)
	}
	if replay, found, err := s.Replay(t.Context(), scope, m); err != nil || !found || string(replay) != string(body) {
		t.Fatal("current explicit replay failed", err)
	}
	if got := receiptRows(t, s.DB(), `SELECT * FROM receipts WHERE instance_id='`+predecessor+`'`); !reflect.DeepEqual(got, prior) {
		t.Fatal("current mutation rewrote predecessor receipt")
	}
	if got := receiptRows(t, s.DB(), `SELECT count(*) FROM receipts`); !reflect.DeepEqual(got, [][]string{{"2"}}) {
		t.Fatal("cross-instance key histories collided")
	}
	oldScope := scope
	oldScope.instanceID = predecessor
	_, _, err = s.Replay(t.Context(), oldScope, m)
	receiptCode(t, err, "unauthorized")
	changed := m
	changed.Request = "different"
	_, _, err = s.Replay(t.Context(), scope, changed)
	receiptCode(t, err, "idempotency_conflict")
	otherWorker := scope
	otherWorker.WorkerID = ""
	_, _, err = s.Replay(t.Context(), otherWorker, m)
	receiptCode(t, err, "idempotency_conflict")
	if _, err = s.DB().Exec(`UPDATE grants SET can_write=0 WHERE project_id='project'`); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Replay(t.Context(), scope, changed)
	receiptCode(t, err, "forbidden")
	if _, err = s.DB().Exec(`UPDATE credentials SET revoked=1 WHERE id='credential'`); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.Replay(t.Context(), scope, m)
	receiptCode(t, err, "unauthorized")
	if calls != 1 {
		t.Fatal("refusals invoked mutation")
	}
}

func TestReceiptSchemaStartupRequiresStampedTimestamp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	s, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var stamp int
	if err = s.DB().QueryRow(`PRAGMA user_version`).Scan(&stamp); err != nil || stamp != schemaVersion {
		_ = s.Close()
		t.Fatalf("fresh database has version %d, want %d: %v", stamp, schemaVersion, err)
	}
	if _, err = s.DB().Exec(`ALTER TABLE receipts DROP COLUMN created_at`); err != nil {
		_ = s.Close()
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(t.Context(), dir)
	if s != nil {
		_ = s.Close()
		t.Fatal("startup accepted a missing stamped receipt timestamp")
	}
	receiptCode(t, err, "schema_invalid")
	u := databaseURL(filepath.Join(dir, "firecontroller.sqlite"))
	u.RawQuery = "mode=ro"
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := receiptRows(t, db, `SELECT (SELECT user_version FROM pragma_user_version),
		(SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='connector_credentials'),
		(SELECT count(*) FROM pragma_table_info('receipts') WHERE name='created_at')`); !reflect.DeepEqual(got, [][]string{{strconv.Itoa(stamp), "1", "0"}}) {
		t.Fatalf("refused startup changed the retained schema: %v", got)
	}
}

func TestReceiptSchemaRetainsNonUniqueIndex(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	s, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB().Exec(`CREATE INDEX receipt_time_lookup ON receipts(created_at)`); err != nil {
		_ = s.Close()
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := receiptRows(t, s.DB(), `SELECT name FROM pragma_index_list('receipts') WHERE origin='c'`); !reflect.DeepEqual(got, [][]string{{"receipt_time_lookup"}}) {
		t.Fatalf("ordinary non-unique index not retained: %v", got)
	}
}

func TestReceiptSchemaRequiresBinaryIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, ddl string
		valid     bool
	}{
		{"canonical", receiptCurrentTable, true},
		{"explicit default column collation", strings.Replace(receiptCurrentTable, "key TEXT NOT NULL", "key TEXT NOT NULL COLLATE BINARY", 1), true},
		{"explicit default before null check", strings.Replace(receiptCurrentTable, "key TEXT NOT NULL", `key TEXT COLLATE "binary" NOT NULL`, 1), true},
		{"multiple column collations", strings.Replace(receiptCurrentTable, "key TEXT NOT NULL", "key TEXT COLLATE BINARY NOT NULL COLLATE BINARY", 1), false},
		{"wrong default after explicit binary", strings.Replace(receiptCurrentTable, "key TEXT NOT NULL", "key TEXT COLLATE BINARY NOT NULL COLLATE NOCASE", 1), false},
		{"column collation", strings.Replace(receiptCurrentTable, "key TEXT NOT NULL", "key TEXT COLLATE RTRIM NOT NULL", 1), false},
		{"primary collation", strings.Replace(receiptCurrentTable, "target,key))", "target,key COLLATE RTRIM))", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err = db.Exec(tc.ddl); err != nil {
				t.Fatal(err)
			}
			err = ValidateRetainedReceiptSchema(t.Context(), db)
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				receiptCode(t, err, "schema_invalid")
			}
		})
	}
}

func TestReceiptSchemaOnlyAllowsOrdinaryLookupIndexes(t *testing.T) {
	for _, tc := range []struct{ name, definition string }{
		{"expression", `CREATE INDEX fixture_receipt_index ON receipts((1))`},
		{"partial", `CREATE INDEX fixture_receipt_index ON receipts(created_at) WHERE created_at IS NOT NULL`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			// Harmless locally authored schema fixtures on an empty database;
			// inspect only index metadata, never perform an affected write.
			for _, definition := range []string{receiptCurrentTable, tc.definition} {
				if _, err := db.Exec(definition); err != nil {
					t.Fatal(err)
				}
			}
			receiptCode(t, ValidateRetainedReceiptSchema(t.Context(), db), "schema_invalid")
		})
	}
}
