package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

func TestV7CutoverClassifiesTransactionDoneAfterOwnDeadline(t *testing.T) {
	parent := t.Context()
	ctx, cancel := context.WithTimeoutCause(parent, 0, errV7CutoverBudget)
	defer cancel()
	commitErr := preserveV7CutoverStorageError(sql.ErrTxDone)
	if !errors.Is(commitErr, sql.ErrTxDone) {
		t.Fatal("transaction outcome normalized before deadline classification")
	}
	got := finishV7CutoverError(parent, ctx, commitErr, sql.ErrTxDone)
	var failure *core.Error
	if !errors.As(got, &failure) || failure.Code != "schema_migration_timeout" || !strings.Contains(got.Error(), "rollback could not be confirmed") {
		t.Fatalf("unexpected timeout result: %v", got)
	}
	got = finishV7CutoverError(parent, parent, commitErr, sql.ErrTxDone)
	if !errors.As(got, &failure) || failure.Code != "storage_unavailable" || errors.Is(got, sql.ErrTxDone) {
		t.Fatalf("unexpected non-timeout result: %v", got)
	}
}

func TestV7CutoverRefusesSharedDirectoryBeforeChangingDatabase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not checked on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "firecontroller.sqlite")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := openCutoverDB(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "PRAGMA user_version=7"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	err = upgradeInstalledV7(t.Context(), dir, time.Minute, core.WithSchemaMigrationTimeout(time.Minute))
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Code != "configuration_invalid" || !strings.Contains(err.Error(), "private directory") {
		t.Fatalf("unexpected directory refusal: %v", err)
	}
	db, err = openCutoverDB(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version != 7 {
		t.Fatalf("version=%d err=%v", version, err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// This synthetic database has no production catalog. A private directory
	// reaches the still-intact catalog check instead of the permission refusal.
	err = upgradeInstalledV7(t.Context(), dir, time.Minute, core.WithSchemaMigrationTimeout(time.Minute))
	if err == nil || !strings.Contains(err.Error(), "supported v7 catalog") {
		t.Fatalf("expected the untouched catalog validation: %v", err)
	}
}
