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

func TestCurrentSchemaInstallCallbackFailureRollsBackAndCanRetry(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const domain = "fixture_install_retry"
	const key = "schema:" + domain
	objects := []SchemaObject{{Type: "table", Name: domain, Table: domain, SQL: "CREATE TABLE fixture_install_retry(id INTEGER PRIMARY KEY)"}}
	match := func(actual, expected string) bool { return actual == expected }
	sentinel := Fail("fixture_install_failed", "Fixture installation failed.", 500)
	calls := 0
	install := func(ctx context.Context, conn *sql.Conn) error {
		calls++
		if _, err := conn.ExecContext(ctx, "INSERT INTO fixture_install_retry VALUES(1)"); err != nil {
			return err
		}
		if calls == 1 {
			return sentinel
		}
		return nil
	}
	ensure := func() error {
		return store.EnsureCurrentSchemaWithInstall(ctx, domain, 1, objects, match, install, nil)
	}

	if err := ensure(); err != sentinel {
		t.Fatalf("first install error = %v, want exact callback error %v", err, sentinel)
	}
	var tableExists, stampExists bool
	if err := store.DB().QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM sqlite_schema WHERE name=?),
		EXISTS(SELECT 1 FROM metadata WHERE key=?)`, domain, key).Scan(&tableExists, &stampExists); err != nil {
		t.Fatal(err)
	}
	if tableExists || stampExists {
		t.Fatalf("failed install retained table=%v or stamp=%v", tableExists, stampExists)
	}
	if err := ensure(); err != nil {
		t.Fatalf("retry install: %v", err)
	}
	var count int
	var stamp string
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*), (SELECT value FROM metadata WHERE key=?) FROM fixture_install_retry", key).Scan(&count, &stamp); err != nil {
		t.Fatal(err)
	}
	if count != 1 || stamp != "1" || calls != 2 {
		t.Fatalf("retry installed rows=%d stamp=%q callback calls=%d", count, stamp, calls)
	}
}
