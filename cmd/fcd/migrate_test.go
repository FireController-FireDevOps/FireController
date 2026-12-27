package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func migrationResult(t *testing.T, ctx context.Context, args ...string) (int, map[string]string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(ctx, append([]string{"migrate"}, args...), &stdout, &stderr)
	var output map[string]string
	if code == 0 {
		if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
			t.Fatalf("invalid migration JSON %q: %v", stdout.String(), err)
		}
	} else if stdout.Len() != 0 {
		t.Fatalf("failed migration reported success: exit %d output %s diagnostics %s", code, stdout.String(), stderr.String())
	}
	return code, output, stderr.String()
}

func TestMigrateCreatesSchemaAndIsIdempotent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	for round := 0; round < 2; round++ {
		code, result, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir, "--validate-source")
		if code != 0 || result["state"] != "migrated" || result["quick_check"] != "ok" || result["source_validation"] != "ok" ||
			result["schema_changed"] != strconv.FormatBool(round == 0) || result["schema_seconds"] == "" {
			t.Fatalf("round %d migration exit %d result %+v diagnostics %s", round, code, result, diagnostic)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var base, boots int
	var jobStamp string
	if err = db.QueryRow(`PRAGMA user_version`).Scan(&base); err != nil || base != core.BaseSchemaVersion {
		t.Fatalf("wrong base catalog: %d %v", base, err)
	}
	if err = db.QueryRow(`SELECT value FROM metadata WHERE key='schema:jobs'`).Scan(&jobStamp); err != nil || jobStamp != strconv.Itoa(jobs.SchemaVersion) || jobStamp != "14" {
		t.Fatalf("migration replaced the active jobs lineage: %q %v", jobStamp, err)
	}
	if err = db.QueryRow(`SELECT count(*) FROM instance_boots`).Scan(&boots); err != nil || boots != 0 {
		t.Fatalf("migration recorded daemon boot: %d %v", boots, err)
	}
	for _, table := range []string{"jobs", "review_scheduling", "tracking_items", "operator_variable_history", "job_assignment_cutover"} {
		var n int
		if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s absent after migration: %d %v", table, n, err)
		}
	}
	var visitors int
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='job_visitors'`).Scan(&visitors); err != nil || visitors != 0 {
		t.Fatal("future visitor schema was activated", visitors, err)
	}
}

func TestMigrateAcceptsARelativeDataDir(t *testing.T) {
	t.Chdir(t.TempDir())
	for round := 0; round < 2; round++ {
		if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", "data", "--validate-source"); code != 0 {
			t.Fatalf("round %d: exit %d diagnostic %s", round, code, diagnostic)
		}
	}
	if _, err := os.Stat(filepath.Join("data", "firecontroller.sqlite")); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateRejectsInvalidArgumentsBeforeState(t *testing.T) {
	for _, extra := range [][]string{{"extra"}, {"--timeout", "0"}, {"--timeout", "25h"}, {"--domain-timeout", "0"}, {"--domain-timeout", "25h"}} {
		dir := filepath.Join(t.TempDir(), "not-created")
		args := append([]string{"--data-dir", dir}, extra...)
		if code, _, diagnostic := migrationResult(t, t.Context(), args...); code != 2 {
			t.Fatalf("%v: exit %d diagnostic %s", extra, code, diagnostic)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("invalid args created state: %v", err)
		}
	}
	if code, _, diagnostic := migrationResult(t, t.Context()); code != 2 {
		t.Fatalf("missing data directory: exit %d diagnostic %s", code, diagnostic)
	}
}

func TestMigrationCommandHelp(t *testing.T) {
	for _, command := range []string{"migrate", "catalog-check"} {
		for _, help := range []string{"-h", "--help"} {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{command, help}, &stdout, &stderr)
			option := "-review-catalog"
			if command == "migrate" {
				option = "-domain-timeout"
			}
			if code != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), option) || !strings.Contains(stdout.String(), "fcd "+command) {
				t.Fatalf("%s %s: exit %d, stdout %q stderr %q", command, help, code, stdout.String(), stderr.String())
			}
		}
	}
}

func TestMigrateInvalidFlagDoesNotExposeArgumentValue(t *testing.T) {
	const sentinel = "SYNTHETIC_INVALID_DURATION"
	const usage = "Use: fcd migrate --data-dir DIR [--timeout DURATION] [--domain-timeout DURATION] [--validate-source] [--backfills]."
	for _, flag := range []string{"--timeout", "--domain-timeout"} {
		t.Run(flag, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "not-created")
			code, _, output := migrationResult(t, t.Context(), "--data-dir", dir, flag, sentinel)
			var diagnostic struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if code != 2 || strings.Contains(output, sentinel) || json.Unmarshal([]byte(output), &diagnostic) != nil ||
				diagnostic.Error.Code != "configuration_invalid" || diagnostic.Error.Message != usage {
				t.Fatal("invalid flag did not return only the fixed diagnostic", code, output)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("invalid flag created state: %v", err)
			}
		})
	}
}

func TestMigrateCancelledBeforeState(t *testing.T) {
	for _, mode := range []string{"cancelled", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "not-created")
			var ctx context.Context
			var cancel context.CancelFunc
			if mode == "cancelled" {
				ctx, cancel = context.WithCancel(t.Context())
				cancel()
			} else {
				ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				defer cancel()
			}
			if code, _, diagnostic := migrationResult(t, ctx, "--data-dir", dir); code != 3 {
				t.Fatalf("%s migrate exit %d diagnostic %s", mode, code, diagnostic)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("%s migration created state: %v", mode, err)
			}
		})
	}
}

func TestMigrationQuickCheckDistinguishesInterruptedQueryFromIntegrityFailure(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if check, err := migrationQuickCheck(t.Context(), db); err != nil || check != "ok" {
		t.Fatalf("healthy quick check: %q %v", check, err)
	}
	assertDiagnostic := func(ctx context.Context, wantCode, wantMessage string) {
		t.Helper()
		check, err := migrationQuickCheck(ctx, db)
		var diagnostic bytes.Buffer
		diagnosticError(&diagnostic, err)
		if check != "" || err == nil || !strings.Contains(diagnostic.String(), `"code":"`+wantCode+`"`) || !strings.Contains(diagnostic.String(), wantMessage) || strings.Contains(diagnostic.String(), "PRIVATE_FIXTURE") {
			t.Fatalf("quick check: result %q err %v diagnostic %s", check, err, diagnostic.String())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assertDiagnostic(ctx, "overloaded", "deadline or cancellation prevented completion")
	// Hold the only connection to ensure the actual submitted query waits
	// until its caller deadline; no clock race with a tiny in-memory scan.
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 20*time.Millisecond)
	assertDiagnostic(ctx, "overloaded", "deadline or cancellation prevented completion")
	cancel()
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	// An actual SQLite CHECK violation is reported by a completed quick_check.
	if _, err = db.Exec(`CREATE TABLE PRIVATE_FIXTURE(value INTEGER CHECK (value > 0)); PRAGMA ignore_check_constraints=ON; INSERT INTO PRIVATE_FIXTURE VALUES (-1); PRAGMA ignore_check_constraints=OFF;`); err != nil {
		t.Fatal(err)
	}
	assertDiagnostic(t.Context(), "storage_unavailable", "failed its integrity check")
}

func TestMigrateRefusesUnknownAndUnsupportedLineage(t *testing.T) {
	for _, version := range []int{0, 7, 99} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			dir := t.TempDir()
			path := seedSyntheticRollbackV7(t, dir)
			db, err := openCutoverDB(path, "rw")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(`PRAGMA user_version=` + strconv.Itoa(version)); err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir)
			if code != 3 || !strings.Contains(diagnostic, `"code":"schema_unsupported"`) {
				t.Fatalf("v%d unexpectedly accepted or wrong refusal: %d %s", version, code, diagnostic)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("refused v%d database changed: %v", version, err)
			}
			if _, err = os.Stat(filepath.Join(dir, "bootstrap-admin.token")); !os.IsNotExist(err) {
				t.Fatalf("refused catalog created bootstrap authority: %v", err)
			}
		})
	}
}

func TestMigrateRefusesDonorJobsStampWithoutRestamping(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir); code != 0 {
		t.Fatalf("initial migration: %d %s", code, diagnostic)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE metadata SET value='27' WHERE key='schema:jobs'`); err != nil {
		t.Fatal(err)
	}
	if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir); code != 3 || !strings.Contains(diagnostic, "schema_unsupported") {
		t.Fatalf("foreign jobs lineage accepted: %d %s", code, diagnostic)
	}
	var stamp string
	var visitors int
	if err = db.QueryRow(`SELECT value FROM metadata WHERE key='schema:jobs'`).Scan(&stamp); err != nil || stamp != "27" {
		t.Fatal("foreign jobs stamp was rewritten", stamp, err)
	}
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name='job_visitors'`).Scan(&visitors); err != nil || visitors != 0 {
		t.Fatal("future job visibility was installed on the foreign lineage", visitors, err)
	}
}

func TestMigrateRejectsUnsafeDirectoryAndIncompleteRestore(t *testing.T) {
	if runtime.GOOS != "windows" {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir); code != 3 {
			t.Fatalf("unsafe directory accepted: %d %s", code, diagnostic)
		}
		if _, err := os.Stat(filepath.Join(dir, "firecontroller.sqlite")); !os.IsNotExist(err) {
			t.Fatalf("unsafe directory received a DB: %v", err)
		}
		linkDir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "sentinel")
		if err := os.WriteFile(outside, []byte("not a database"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(linkDir, "firecontroller.sqlite")); err != nil {
			t.Fatal(err)
		}
		if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", linkDir); code != 3 {
			t.Fatalf("database symlink accepted: %d %s", code, diagnostic)
		}
		if content, err := os.ReadFile(outside); err != nil || string(content) != "not a database" {
			t.Fatalf("symlink target changed: %q %v", content, err)
		}
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, ".restore-in-progress")
	if err := os.WriteFile(marker, []byte("held"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir); code != 3 {
		t.Fatalf("inactive restore accepted: %d %s", code, diagnostic)
	}
	if content, err := os.ReadFile(marker); err != nil || string(content) != "held" {
		t.Fatalf("restore custody marker changed: %q %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "firecontroller.sqlite")); !os.IsNotExist(err) {
		t.Fatalf("incomplete restore received DB: %v", err)
	}
}

func TestMigrateRefusesUnknownPendingBackfill(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir, "--backfills"); code != 0 {
		t.Fatalf("initial migration: %d %s", code, diagnostic)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO metadata(key,value) VALUES('backfill:from_a_newer_binary','{"cursor":""}')`); err != nil {
		t.Fatal(err)
	}
	if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir, "--backfills"); code != 3 || !strings.Contains(diagnostic, "schema_unsupported") {
		t.Fatalf("unknown pending backfill: %d %s", code, diagnostic)
	}
	// Exercise the shared daemon schema path too: the CLI's preliminary
	// read is not a substitute for the startup guard.
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	err = ensureDaemonStorage(t.Context(), store, false, daemonStorageStartup{migrationTimeout: core.DefaultSchemaMigrationTimeout})
	_ = store.Close()
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Code != "schema_unsupported" {
		t.Fatal("shared startup accepted unknown backfill", err)
	}
	var retained string
	if err = db.QueryRow(`SELECT value FROM metadata WHERE key='backfill:from_a_newer_binary'`).Scan(&retained); err != nil || retained != `{"cursor":""}` {
		t.Fatal("unknown marker modified", retained, err)
	}
}

func TestMigrateValidateSourceUsesSeparateBackupInventory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir, "--validate-source"); code != 0 {
		t.Fatalf("initial migration: %d %s", code, diagnostic)
	}
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.EnsureSchema(t.Context(), "coordination_extension", []string{`CREATE TABLE coordination_extension(id TEXT PRIMARY KEY)`}); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir); code != 0 {
		t.Fatalf("serving-compatible catalog refused by migration: %d %s", code, diagnostic)
	}
	if code, _, diagnostic := migrationResult(t, t.Context(), "--data-dir", dir, "--validate-source"); code != 3 || !strings.Contains(diagnostic, "backup_invalid") {
		t.Fatalf("backup-incompatible source accepted: %d %s", code, diagnostic)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var boots int
	if err = db.QueryRow(`SELECT count(*) FROM instance_boots`).Scan(&boots); err != nil || boots != 0 {
		t.Fatal("migration recorded daemon boot", boots, err)
	}
}

func TestCatalogCheckMatchesDaemonValidation(t *testing.T) {
	path, _ := privateTestCatalog(t, []string{"cli"})
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"catalog-check", "--review-catalog", path}, &stdout, &stderr); code != 0 || stdout.String() != "{\"catalog\":\"valid\"}\n" {
		t.Fatalf("valid catalog: code %d stdout %q diagnostics %q", code, stdout.String(), stderr.String())
	}
	invalid := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(invalid, []byte(`{"PRIVATE_FIXTURE_SECRET":"unusable"}`), 0600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"catalog-check", "--review-catalog", invalid}, &stdout, &stderr); code != 1 || stdout.Len() != 0 || strings.Contains(stderr.String(), "PRIVATE_FIXTURE_SECRET") {
		t.Fatalf("invalid catalog: code %d stdout %q diagnostics %q", code, stdout.String(), stderr.String())
	}
}
