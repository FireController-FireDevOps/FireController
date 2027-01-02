package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestMigrateCreatesSchemaAndIsIdempotent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	for round := 0; round < 2; round++ {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"migrate", "--data-dir", dir}, &stdout, &stderr); code != 0 {
			t.Fatalf("round %d: code %d diagnostics %s", round, code, stderr.String())
		}
		var result map[string]string
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result["state"] != "migrated" || result["quick_check"] != "ok" {
			t.Fatalf("round %d: unexpected result %q %v", round, stdout.String(), err)
		}
		// A deploy charges schema changes to the handover pause; a rerun has none.
		if want := strconv.FormatBool(round == 0); result["schema_changed"] != want || result["schema_seconds"] == "" {
			t.Fatalf("round %d: schema change reported %q, want %s", round, stdout.String(), want)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Spot-check domains created by different packages in the shared sequence.
	for _, table := range []string{"jobs", "review_scheduling", "tracking_items", "operator_variable_history"} {
		var n int
		if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s missing after migrate: %v", table, err)
		}
	}
}

// The upgrade lets a worker's page hold messages and keeps every message and
// reply people already have, read or not.
func TestMigrateKeepsPageMessages(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	migrate := func() {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"migrate", "--data-dir", dir, "--validate-source"}, &stdout, &stderr); code != 0 {
			t.Fatalf("migrate code %d: %s", code, stderr.String())
		}
	}
	migrate()
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	read := func(query string) (value string) {
		t.Helper()
		if err := db.QueryRow(query).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	schema := `SELECT group_concat(sql,';') FROM (SELECT sql FROM sqlite_schema WHERE tbl_name IN ('page_questions','page_replies','inbox_branch_notices') AND sql IS NOT NULL ORDER BY name)`
	rows := `SELECT (SELECT group_concat(message_id||conversation_id||page||page_id||question,',') FROM page_questions)||'|'||(SELECT group_concat(message_id||question_id||read||late,',') FROM page_replies)||'|'||(SELECT group_concat(message_id||kind||quiet||inactive,',') FROM inbox_branch_notices)`
	baseline := read(schema)
	old := strings.Replace(read(`SELECT sql FROM sqlite_schema WHERE name='page_questions'`), `'job','worker'`, `'job'`, 1)
	oldNotices := read(`SELECT replace(replace(sql,',''project_review'')',')'),'kind IN (''friction_review'')','kind=''friction_review''') FROM sqlite_schema WHERE name='inbox_branch_notices'`)
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF; DROP TABLE page_questions; ` + old + `;
		CREATE INDEX page_questions_page ON page_questions(project_id,page,page_id);
		CREATE INDEX page_questions_conversation ON page_questions(project_id,conversation_id);
		DROP TABLE inbox_branch_notices; ` + oldNotices + `;
		` + read(`SELECT sql FROM sqlite_schema WHERE name='inbox_branch_notices_red'`) + `;
		DROP INDEX inbox_conversation_root_message;
		DROP INDEX inbox_recipient_pending;
		CREATE INDEX inbox_wake_pending ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE outbox_state IN (1,2);
		UPDATE metadata SET value='14' WHERE key='schema:inbox';
		INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Fixture',1,'example/fixture');
		INSERT INTO workers(project_id,id,name) VALUES('p','w','Agent'),('p','mail','Page questions');
		INSERT INTO inbox_conversations(project_id,id,root_message_id) VALUES('p','c','q1');
		INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at,kind,question_state) VALUES
		 ('p','q1','c','mail','w',NULL,'One','2026-12-23T00:00:00Z','question','answered'),('p','q2','c','mail','w','q1','Two','2026-12-23T00:01:00Z','question','answered');
		INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at) VALUES
		 ('p','r1','c','w','mail','q1','Yes','2026-12-23T00:02:00Z'),('p','r2','c','w','mail','q2','No','2026-12-23T00:03:00Z');
		INSERT INTO inbox_recipient_state(project_id,message_id,worker_id,seen,acknowledged,revision) VALUES('p','q1','w',1,1,3),('p','q2','w',1,1,3),('p','r1','mail',0,0,1),('p','r2','mail',0,0,1);
		INSERT INTO page_questions(project_id,message_id,conversation_id,page,page_id,question) VALUES('p','q1','c','job','j','One'),('p','q2','c','job','j','Two');
		INSERT INTO inbox_branch_notices(project_id,message_id,kind,branch,pull_number,checks,quiet,inactive) VALUES('p','r1','friction_review','',0,'',1,1),('p','r2','queued_merge','develop',7,'',0,0);
		INSERT INTO page_replies(project_id,message_id,question_id,read,late) VALUES('p','r1','q1',1,1),('p','r2','q2',0,0)`); err != nil {
		t.Fatal(err)
	}
	kept := read(rows)
	migrate()
	migrate()
	if version := read(`SELECT value FROM metadata WHERE key='schema:inbox'`); version != "17" || read(schema) != baseline {
		t.Fatalf("inbox v%s differs from the baseline: %s", version, read(schema))
	}
	if got := read(rows); got != kept {
		t.Fatalf("messages changed: %q, was %q", got, kept)
	}
	if left := read(`SELECT count(*) FROM pragma_foreign_key_check`); left != "0" {
		t.Fatalf("%s broken links after the upgrade", left)
	}
}

func TestMigrateAcceptsARelativeDataDir(t *testing.T) {
	t.Chdir(t.TempDir())
	for round := 0; round < 2; round++ {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"migrate", "--data-dir", "data", "--validate-source"}, &stdout, &stderr); code != 0 {
			t.Fatalf("round %d: code %d diagnostics %s", round, code, stderr.String())
		}
	}
	if _, err := os.Stat(filepath.Join("data", "firecontroller.sqlite")); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateRejectsInvalidArguments(t *testing.T) {
	for _, args := range [][]string{{"migrate"}, {"migrate", "--data-dir", ""}, {"migrate", "--data-dir", t.TempDir(), "extra"}, {"migrate", "--data-dir", t.TempDir(), "--timeout", "0"}} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != 2 || stdout.Len() != 0 {
			t.Fatalf("%v: code %d stdout %q", args, code, stdout.String())
		}
	}
}

func TestMigrateValidateSourceCatchesStartupRefusal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	migrate := func() (int, map[string]string) {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"migrate", "--data-dir", dir, "--domain-timeout", "30s", "--validate-source"}, &stdout, &stderr)
		var result map[string]string
		_ = json.Unmarshal(stdout.Bytes(), &result)
		return code, result
	}
	if code, result := migrate(); code != 0 || result["source_validation"] != "ok" {
		t.Fatalf("clean database: code %d result %v", code, result)
	}
	// A record the startup validator refuses (as on 4 Dec 2026) must stop the
	// rehearsal instead of passing it.
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO metadata(key,value) VALUES('retention:last_pass','{"unknown_key":1}')`); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if code, result := migrate(); code == 0 {
		t.Fatalf("refused source passed: %v", result)
	}
	// The rehearsal must leave no daemon boot, even when validation fails.
	var boots int
	if err := db.QueryRow(`SELECT count(*) FROM instance_boots`).Scan(&boots); err != nil || boots != 0 {
		t.Fatalf("migration recorded a boot: count %d error %v", boots, err)
	}

	args := []string{"--data-dir", dir, "--listen", "127.0.0.1:0",
		"--backup-destination", filepath.Join(t.TempDir(), "backups"), "--backup-interval", "24h", "--backup-keep", "2"}
	for attempt := 1; attempt <= 3; attempt++ {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), args, &stdout, &stderr)
		if code != 3 || !strings.Contains(stderr.String(), `"code":"backup_invalid"`) || stdout.Len() != 0 {
			t.Fatalf("attempt %d: code %d stdout %q diagnostics %q", attempt, code, stdout.String(), stderr.String())
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM instance_boots WHERE clean_shutdown=0`).Scan(&boots); err != nil || boots != 3 {
		t.Fatalf("failed startup records: count %d error %v", boots, err)
	}
	if _, err := db.Exec(`DELETE FROM metadata WHERE key='retention:last_pass'`); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stdout := &output{ready: make(chan struct{})}
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- run(ctx, args, stdout, &stderr) }()
	select {
	case <-stdout.ready:
	case code := <-done:
		t.Fatalf("recovery stopped before serving: code %d diagnostics %s", code, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatal("recovery did not start serving")
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("recovery shutdown: code %d diagnostics %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("recovered daemon did not shut down")
	}
	var severity, detail string
	err = db.QueryRow(`SELECT severity,detail FROM instance_health_issues WHERE kind='unclean_restart' AND state='open'`).Scan(&severity, &detail)
	if err != nil || severity != "critical" || !strings.Contains(detail, "managed backup startup validation") || !strings.Contains(detail, "3 unclean starts") {
		t.Fatalf("restart issue: severity %q detail %q error %v", severity, detail, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM instance_boots WHERE clean_shutdown=1`).Scan(&boots); err != nil || boots != 1 {
		t.Fatalf("orderly shutdown records: count %d error %v", boots, err)
	}
}

// A pending backfill this binary does not run would leave its readers
// trusting incomplete derived data, so migrate (and the daemon, which shares
// ensureDaemonSchemas) refuses it before serving; --backfills accepts the flag.
func TestMigrateRefusesUnknownPendingBackfill(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"migrate", "--data-dir", dir, "--backfills"}, &stdout, &stderr); code != 0 {
		t.Fatalf("migrate code %d: %s", code, stderr.String())
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO metadata(key,value) VALUES('backfill:from_a_newer_binary','{"cursor":""}')`); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"migrate", "--data-dir", dir}, &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "schema_unsupported") {
		t.Fatalf("unknown pending backfill: code %d, diagnostics %s", code, stderr.String())
	}
}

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

// The predecessor uses the same user_version and domain versions. Adding
// the lifecycle table and triggers still takes place in the handover pause.
func TestMigrateReportsAdditiveWorkerSchema(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	migrate := func(want string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"migrate", "--data-dir", dir, "--validate-source"}, &stdout, &stderr); code != 0 {
			t.Fatalf("migrate code %d: %s", code, stderr.String())
		}
		var result map[string]string
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result["schema_changed"] != want {
			t.Fatalf("expected schema_changed=%s, got %q: %v", want, stdout.String(), err)
		}
	}
	migrate("true")
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`DROP TRIGGER worker_lifecycle_job_update;
		DROP TRIGGER worker_lifecycle_job_delete;
		DROP TRIGGER worker_lifecycle_wake_claim;
		DROP TABLE worker_lifecycles`)
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	migrate("true")
	migrate("false")
}
