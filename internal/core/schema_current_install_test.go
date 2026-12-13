package core

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestCurrentSchemaInstallCallbackRunsOnlyBeforeInitialStamp(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	objects := []SchemaObject{{Type: "table", Name: "fixture_initial_proof", Table: "fixture_initial_proof", SQL: "CREATE TABLE fixture_initial_proof(id INTEGER PRIMARY KEY)"}}
	match := func(actual, expected string) bool { return actual == expected }
	calls := 0
	install := func(ctx context.Context, conn *sql.Conn) error {
		calls++
		var stamped bool
		if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM metadata WHERE key='schema:fixture_initial_proof')").Scan(&stamped); err != nil {
			return err
		}
		if stamped {
			t.Fatal("installation ran after the version was stamped")
		}
		_, err := conn.ExecContext(ctx, "INSERT INTO fixture_initial_proof VALUES(1)")
		return err
	}
	for i := 0; i < 2; i++ {
		if err := store.EnsureCurrentSchemaWithInstall(ctx, "fixture_initial_proof", 1, objects, match, install, nil); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM fixture_initial_proof").Scan(&count); err != nil || count != 1 || calls != 1 {
		t.Fatalf("initial data=%d install calls=%d err=%v", count, calls, err)
	}
}
