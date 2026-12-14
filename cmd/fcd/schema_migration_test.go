package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/opvars"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestDaemonSchemaMigrationTimeoutRejectsBeforeState(t *testing.T) {
	for _, value := range []string{"0", "-1s", "24h1ns", "private-invalid-duration", "9223372036854775808ns"} {
		t.Run(value, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "absent")
			args := []string{"--data-dir", dir, "--listen", "127.0.0.1:0", "--schema-migration-timeout", value,
				"--review-catalog", "must-not-load-catalog", "--github-token-file", "must-not-load-token"}
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !json.Valid(stderr.Bytes()) {
				t.Fatalf("invalid migration budget continued: code%d diagnostics%s", code, stderr.String())
			}
			if strings.Contains(stderr.String(), "private-invalid-duration") {
				t.Fatal("invalid duration leaked private argument")
			}
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid migration budget created state", err)
			}
		})
	}
}

func TestGuardedDaemonStoreUsesMigrationBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, err := openGuardedDaemonStore(t.Context(), filepath.Join(t.TempDir(), "private"), core.WithSchemaMigrationTimeout(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		err = store.EnsureSchemaVersion(t.Context(), "daemon_budget_probe", 1, nil, func(ctx context.Context, _ *sql.Conn) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) != time.Minute {
				t.Fatal("daemon guard lost configured per-domain budget", time.Until(deadline))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestDaemonSchemaMigrationFailurePrecedesListen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	// The additive comparison schema is reached after earlier domain schemas.
	// Refuse a newer retained version rather than modify or discard it.
	if _, err := store.DB().Exec(`INSERT INTO metadata(key,value) VALUES('schema:review_comparison','3')`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// If startup tries to listen before finishing schemas, the occupied socket
	// produces listen_failed instead of the required schema refusal.
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--data-dir", dir, "--listen", occupied.Addr().String(), "--schema-migration-timeout", "24h"}, &stdout, &stderr)
	var diagnostic struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(stderr.Bytes(), &diagnostic); err != nil || code != 3 || stdout.Len() != 0 || diagnostic.Error.Code != "schema_unsupported" {
		t.Fatalf("migration failure did not precede listen: code%d diagnostics%s err%v", code, stderr.String(), err)
	}
	store, err = core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var version string
	if err := store.DB().QueryRow(`SELECT value FROM metadata WHERE key='schema:review_comparison'`).Scan(&version); err != nil || version != "3" {
		t.Fatal("startup changed refused schema authority", version, err)
	}
	var count int
	if err := store.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE 'review_comparison_%'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("startup installed refused comparison schema", count, err)
	}
}

func TestDaemonServingCatalogAllowsBackupInventoryExtensionOnlyWhenScheduleDisabled(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureSchema(t.Context(), "coordination_extension", []string{
		`CREATE TABLE coordination_extension(id TEXT PRIMARY KEY)`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	base := []string{"--data-dir", dir, "--listen", occupied.Addr().String()}
	for _, tc := range []struct {
		flags []string
		code  string
	}{
		{code: "listen_failed"},
		{flags: []string{"--backup-destination", filepath.Join(t.TempDir(), "backup"), "--backup-interval", "1m", "--backup-keep", "1"}, code: "backup_invalid"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), append(base, tc.flags...), &stdout, &stderr)
		var diagnostic struct {
			Error struct{ Code string } `json:"error"`
		}
		if err := json.Unmarshal(stderr.Bytes(), &diagnostic); err != nil || code != 3 || stdout.Len() != 0 || diagnostic.Error.Code != tc.code {
			t.Fatalf("want %s before serving: exit %d, diagnostic %q, decode error %v", tc.code, code, stderr.String(), err)
		}
	}
}

func TestInstalledV7InboxGuardRequiresReports(t *testing.T) {
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	tx, err := store.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `CREATE TEMP TABLE inbox_messages (
		kind TEXT NOT NULL, question_state TEXT NOT NULL, close_reason TEXT NOT NULL);
		INSERT INTO inbox_messages VALUES('report','','')`); err != nil {
		t.Fatal(err)
	}
	if err := validateV7InboxReports(t.Context(), tx); err != nil {
		t.Fatalf("retained report should convert: %v", err)
	}
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO inbox_messages VALUES('question','open','')`); err != nil {
		t.Fatal(err)
	}
	var issue *core.Error
	if err := validateV7InboxReports(t.Context(), tx); !errors.As(err, &issue) || issue.Code != "schema_unsupported" {
		t.Fatalf("retained question must be refused: %v", err)
	}
}

func TestInstalledTypedSettingsRemainOutOfOpaqueVariables(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := opvars.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO operator_variable_history VALUES
	 ('','settings.:review.auto_restack',1,'on','test-admin','2026-12-14T00:00:00Z'),
	 ('','operator.value',1,'ordinary','test-admin','2026-12-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := opvars.ValidateSnapshot(ctx, tx); err != nil {
		t.Fatal("valid retained setting:", err)
	}
	values, err := opvars.Effective(ctx, tx, "")
	if err != nil || len(values) != 1 || values[0].Key != "operator.value" {
		t.Fatal("opaque variable read lost its independent namespace", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE operator_variable_history SET value='invalid' WHERE key='settings.:review.auto_restack'`); err != nil {
		t.Fatal(err)
	}
	if err := opvars.ValidateSnapshot(ctx, tx); err == nil {
		t.Fatal("invalid retained setting was accepted")
	}
}

func TestV7StagesRetainedRowsInMainNotTemp(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "synthetic.sqlite")
	db, err := openCutoverDB(path, "rwc")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const chunk = 1 << 20
	rows := 2
	if os.Getenv("FC_TEST_LARGE_V7_COPY") == "1" {
		rows = 72
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE retained (id INTEGER PRIMARY KEY,payload BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (
 SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?
 ) INSERT INTO retained SELECT i,zeroblob(?) FROM n`, rows, chunk); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	qInt := func(query string) int64 {
		t.Helper()
		var value int64
		if err := tx.QueryRowContext(ctx, query).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	tempStore := qInt("PRAGMA temp_store")
	tempBefore := qInt("PRAGMA temp.page_count")
	mainBefore := qInt("PRAGMA main.page_count")
	if _, err := stageV7Table(ctx, tx, "retained", "id,payload"); err != nil {
		t.Fatal(err)
	}
	if got := qInt("SELECT sum(length(payload)) FROM main.v7_copy_retained"); got != int64(rows*chunk) {
		t.Fatalf("staged bytes = %d, want %d", got, rows*chunk)
	}
	tempAfter := qInt("PRAGMA temp.page_count")
	if tempAfter != tempBefore {
		t.Fatalf("full retained copy grew SQLite TEMP: %d -> %d pages", tempBefore, tempAfter)
	}
	mainBytes := (qInt("PRAGMA main.page_count") - mainBefore) * qInt("PRAGMA main.page_size")
	if mainBytes < int64(rows*chunk) {
		t.Fatalf("main staging grew by %d bytes, below %d-byte test data", mainBytes, rows*chunk)
	}
	for _, suffix := range []string{"", "-journal", "-wal"} {
		if info, err := os.Stat(path + suffix); err == nil {
			t.Logf("database volume %s size during staging: %d bytes", fmt.Sprintf("synthetic.sqlite%s", suffix), info.Size())
		}
	}
	t.Logf("temp_store=%d, SQLite TEMP pages %d -> %d, main allocation +%d bytes", tempStore, tempBefore, tempAfter, mainBytes)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name='v7_copy_retained'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("scratch table not rolled back: count=%d, err=%v", count, err)
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM retained").Scan(&count); err != nil || count != rows {
		t.Fatalf("retained source changed: count=%d, err=%v", count, err)
	}
}

func TestV7ReadPositionsAcceptsEmptyQueue(t *testing.T) {
	ctx := t.Context()
	db, err := openCutoverDB(filepath.Join(t.TempDir(), "empty.sqlite"), "rwc")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE review_active_queue_positions (
		project_id TEXT NOT NULL, version_id TEXT NOT NULL, position INTEGER NOT NULL, number INTEGER NOT NULL,
		PRIMARY KEY(project_id,version_id,position))`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	emptyID := fmt.Sprintf("%x", sha256.Sum256([]byte("[]")))
	pairs, err := readV7QueuePositions(ctx, tx, v7QueueVersion{project: "synthetic", id: emptyID, count: 0})
	if err != nil || pairs == nil || len(pairs) != 0 {
		t.Fatalf("valid empty positions = %v, err = %v", pairs, err)
	}
}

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
