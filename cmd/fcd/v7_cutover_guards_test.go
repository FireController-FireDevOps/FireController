package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	sqlite3 "modernc.org/sqlite/lib"

	"github.com/FireController-FireDevOps/FireController/internal/core"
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

func TestV7CutoverPreservesFirstCancellationAcrossRollback(t *testing.T) {
	for _, tt := range []struct {
		name               string
		budget             time.Duration
		waitForOwnDeadline bool
		result             error
		rollback           error
		code               string
		message            string
	}{
		{"own deadline before shutdown", 0, true, context.DeadlineExceeded, nil, "schema_migration_timeout", "was rolled back"},
		{"own deadline before shutdown with unconfirmed rollback", 0, true, sql.ErrTxDone, sql.ErrTxDone, "schema_migration_timeout", "rollback could not be confirmed"},
		{"shutdown before database/sql commit", time.Hour, false, sql.ErrTxDone, sql.ErrTxDone, "overloaded", "deadline or cancellation"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			parent, stop := context.WithCancel(t.Context())
			defer stop()
			ctx, cancel := context.WithTimeoutCause(parent, tt.budget, errV7CutoverBudget)
			defer cancel()
			if tt.waitForOwnDeadline {
				<-ctx.Done()
			}
			stop()
			got := finishV7CutoverError(parent, ctx, tt.result, tt.rollback)
			var failure *core.Error
			if !errors.As(got, &failure) || failure.Code != tt.code || !strings.Contains(failure.Message, tt.message) {
				t.Fatalf("cutover classification = %v, want %s containing %q", got, tt.code, tt.message)
			}
		})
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

// The child creates a hot journal by ending an ordinary SQLite transaction
// abruptly. Nothing edits, deletes, or fabricates the journal file.
func TestV7CutoverRecoversHotRollbackJournal(t *testing.T) {
	const childPath = "FC_TEST_V7_HOT_JOURNAL"
	if path := os.Getenv(childPath); path != "" {
		db, err := openCutoverDB(path, "rw")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), "PRAGMA cache_size=1"); err != nil {
			t.Fatal(err)
		}
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(t.Context(), "PRAGMA user_version=8"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(t.Context(), "UPDATE retained SET payload=randomblob(8192)"); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	dir := t.TempDir()
	path := seedSyntheticRollbackV7(t, dir)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestV7CutoverRecoversHotRollbackJournal$")
	cmd.Env = append(os.Environ(), childPath+"="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("interrupted transaction child: %v: %s", err, out)
	}
	_, err := probeCutoverVersion(t.Context(), path, "ro")
	var coded interface{ Code() int }
	if !errors.As(err, &coded) || coded.Code() != sqlite3.SQLITE_READONLY_ROLLBACK {
		t.Fatalf("synthetic interruption must require SQLite journal recovery, got %v", err)
	}
	err = upgradeInstalledV7(t.Context(), dir, 10*time.Second, core.WithSchemaMigrationTimeout(10*time.Second))
	if err == nil || !strings.Contains(err.Error(), "supported v7 catalog") {
		t.Fatalf("expected the original catalog guard after recovery, got %v", err)
	}
	db, err := openCutoverDB(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, retained int
	if err := db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version != 7 {
		t.Fatalf("the uncommitted version survived recovery: version=%d err=%v", version, err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM retained WHERE payload=zeroblob(8192)").Scan(&retained); err != nil || retained != 12 {
		t.Fatalf("the committed rows did not survive recovery: retained=%d err=%v", retained, err)
	}
}

func TestV7CutoverClassifiesTemplateDirectoryFailureAsStorage(t *testing.T) {
	dir := t.TempDir()
	seedSyntheticRollbackV7(t, dir)
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", missing)
	t.Setenv("TMP", missing)
	t.Setenv("TEMP", missing)
	err := upgradeInstalledV7(t.Context(), dir, 10*time.Second, core.WithSchemaMigrationTimeout(10*time.Second))
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Code != "storage_unavailable" || !strings.Contains(err.Error(), "catalog template directory") || strings.Contains(err.Error(), missing) {
		t.Fatalf("expected sanitized template storage failure, got %v", err)
	}
}

func seedSyntheticRollbackV7(t *testing.T, dir string) string {
	t.Helper()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "firecontroller.sqlite")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := openCutoverDB(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, query := range []string{
		"PRAGMA journal_mode=DELETE",
		"PRAGMA user_version=7",
		"CREATE TABLE retained (id INTEGER PRIMARY KEY, payload BLOB NOT NULL)",
		"WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<12) INSERT INTO retained SELECT n,zeroblob(8192) FROM r",
	} {
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	return path
}
