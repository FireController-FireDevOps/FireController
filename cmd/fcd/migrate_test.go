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

func TestMigrateWakeSchemasMatchesBackupSource(t *testing.T) {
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
	if _, err := db.Exec(`ALTER TABLE connector_event_subscriptions DROP COLUMN last_reminder_at;
		UPDATE metadata SET value='1' WHERE key='schema:connector_events';
		DROP INDEX events_project_resource;
		DROP INDEX review_transitions_admitted;
		DROP INDEX review_hosted_preflight_chat_cooldown;
		DROP INDEX review_finding_routes_basis_source;
		DROP INDEX review_finding_routes_basis_target;
		DROP INDEX review_finding_versions_deferred;
		CREATE INDEX review_finding_versions_deferred ON review_finding_versions(project_id,pull_number) WHERE disposition IN ('deferred','routed');
		UPDATE metadata SET value='6' WHERE key='schema:review_execution_indexes';
		DROP INDEX inbox_sender_unacknowledged_page;
		ALTER TABLE inbox_messages DROP COLUMN close_reason;
		ALTER TABLE inbox_messages DROP COLUMN question_state;
		ALTER TABLE inbox_messages DROP COLUMN kind;
		CREATE INDEX inbox_sender_unacknowledged_page ON inbox_messages(project_id,sender_worker_id,sequence)
		WHERE origin_kind='worker' AND outbox_state<3;
		DROP TABLE page_replies;
		DROP TABLE page_question_people;
		DROP TABLE page_questions;
		DROP INDEX inbox_branch_notices_red;
		ALTER TABLE inbox_branch_notices RENAME TO inbox_contact_notices;
		UPDATE metadata SET value='8' WHERE key='schema:inbox';
		INSERT INTO projects(id,name,github_repository_id,repository)
		VALUES('project_fixture','Fixture',1,'example/fixture');
		INSERT INTO workers(project_id,id,name)
		VALUES('project_fixture','worker_author','Author'),('project_fixture','worker_reader','Reader');
		INSERT INTO inbox_conversations(project_id,id,root_message_id)
		VALUES('project_fixture','conversation_fixture','message_root');
		INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at)
		VALUES('project_fixture','message_root','conversation_fixture','worker_author','worker_reader',NULL,'Original','2026-12-13T00:00:00Z'),
		      ('project_fixture','message_reply','conversation_fixture','worker_reader','worker_author','message_root','Reply','2026-12-13T00:01:00Z');
		INSERT INTO inbox_recipient_state(project_id,message_id,worker_id,seen,acknowledged,revision)
		VALUES('project_fixture','message_root','worker_reader',1,1,3),
		      ('project_fixture','message_reply','worker_author',0,0,1)`); err != nil {
		t.Fatal(err)
	}
	migrate()
	migrate()
	var indexVersion string
	var indexCount int
	if err := db.QueryRow(`SELECT (SELECT value FROM metadata WHERE key='schema:review_execution_indexes'),
		(SELECT count(*) FROM sqlite_schema WHERE type='index' AND name IN
		('events_project_resource','review_transitions_admitted','review_hosted_preflight_chat_cooldown',
		 'review_finding_routes_basis_source','review_finding_routes_basis_target')
		 OR name='review_finding_versions_deferred' AND sql LIKE '%(project_id,run_id,run_version_revision)%')`).Scan(&indexVersion, &indexCount); err != nil || indexVersion != "9" || indexCount != 6 {
		t.Fatalf("review_execution_indexes upgraded to %q with %d expected indexes: %v", indexVersion, indexCount, err)
	}
	var version string
	var preserved int
	if err := db.QueryRow(`SELECT
		(SELECT value FROM metadata WHERE key='schema:inbox'),
		(SELECT count(*) FROM inbox_messages m JOIN inbox_recipient_state s
		 ON s.project_id=m.project_id AND s.message_id=m.id AND s.worker_id=m.recipient_worker_id
		 WHERE m.kind='report' AND m.question_state='' AND m.close_reason='' AND
		 ((m.id='message_root' AND m.body='Original' AND m.reply_to_message_id IS NULL AND m.outbox_state=3 AND s.seen=1 AND s.acknowledged=1 AND s.revision=3) OR
		  (m.id='message_reply' AND m.body='Reply' AND m.reply_to_message_id='message_root' AND m.outbox_state=1 AND s.seen=0 AND s.acknowledged=0 AND s.revision=1)))`).Scan(&version, &preserved); err != nil || version != "15" || preserved != 2 {
		t.Fatalf("upgraded inbox v%s preserved %d reports with receipts: %v", version, preserved, err)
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
	schema := `SELECT group_concat(sql,';') FROM (SELECT sql FROM sqlite_schema WHERE tbl_name IN ('page_questions','page_replies') AND sql IS NOT NULL ORDER BY name)`
	rows := `SELECT (SELECT group_concat(message_id||conversation_id||page||page_id||question,',') FROM page_questions)||'|'||(SELECT group_concat(message_id||question_id||read||late,',') FROM page_replies)`
	baseline := read(schema)
	old := strings.Replace(read(`SELECT sql FROM sqlite_schema WHERE name='page_questions'`), `'job','worker'`, `'job'`, 1)
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF; DROP TABLE page_questions; ` + old + `;
		CREATE INDEX page_questions_page ON page_questions(project_id,page,page_id);
		CREATE INDEX page_questions_conversation ON page_questions(project_id,conversation_id);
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
		INSERT INTO page_replies(project_id,message_id,question_id,read,late) VALUES('p','r1','q1',1,1),('p','r2','q2',0,0)`); err != nil {
		t.Fatal(err)
	}
	kept := read(rows)
	migrate()
	migrate()
	if version := read(`SELECT value FROM metadata WHERE key='schema:inbox'`); version != "15" || read(schema) != baseline {
		t.Fatalf("inbox v%s differs from the baseline: %s", version, read(schema))
	}
	if got := read(rows); got != kept {
		t.Fatalf("messages changed: %q, was %q", got, kept)
	}
	if left := read(`SELECT count(*) FROM pragma_foreign_key_check`); left != "0" {
		t.Fatalf("%s broken links after the upgrade", left)
	}
}

// The upgrade keeps branch notices, renames the contact role with its history,
// feed setting and unsent notice to coordinator, and counts the current head of
// every open PR as announced so it does not repeat old results.
func TestMigrateAddsCINotices(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	migrate := func() {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"migrate", "--data-dir", dir, "--validate-source"}, &stdout, &stderr); code != 0 {
			t.Fatalf("migrate code %d: %s", code, stderr.String())
		}
	}
	schema := func(db *sql.DB) string {
		t.Helper()
		var text string
		if err := db.QueryRow(`SELECT group_concat(sql,';') FROM (SELECT sql FROM sqlite_schema WHERE tbl_name IN ('inbox_branch_notices','page_replies','page_question_people','review_ci_waits','review_ci_results') AND sql IS NOT NULL ORDER BY name)`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	migrate()
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	baseline := schema(db)
	open, closed, base := strings.Repeat("a", 40), strings.Repeat("c", 40), strings.Repeat("b", 40)
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF;
		DROP TABLE review_ci_waits; DROP TABLE review_ci_results;
		UPDATE metadata SET value='1' WHERE key='schema:review_notifications';
		DROP TABLE inbox_branch_notices; DROP TABLE page_replies; DROP TABLE page_question_people;
		CREATE TABLE inbox_contact_notices (project_id TEXT NOT NULL, message_id TEXT NOT NULL,
		 kind TEXT NOT NULL CHECK(kind IN ('branch_red','queued_merge')), branch TEXT NOT NULL, pull_number INTEGER NOT NULL,
		 checks TEXT NOT NULL, quiet INTEGER NOT NULL, inactive INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(project_id,message_id));
		CREATE INDEX inbox_contact_active_branch ON inbox_contact_notices(project_id,branch) WHERE kind='branch_red' AND inactive=0;
		UPDATE metadata SET value='10' WHERE key='schema:inbox';
		INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Fixture',1,'example/fixture');
		INSERT INTO workers(project_id,id,name) VALUES('p','w','Coordinator');
		UPDATE metadata SET value='1' WHERE key='schema:project_roles';
		INSERT INTO project_roles(project_id,role,worker_id,revision,actor_id,updated_at) VALUES('p','contact','w',2,'a','2026-12-13T00:00:00Z'),('p','integrator','w',1,'a','2026-12-13T00:00:00Z');
		INSERT INTO project_role_history(project_id,role,revision,worker_id,actor_id,actor_worker_id,created_at) VALUES('p','contact',1,'w','a','','2026-12-12T00:00:00Z'),('p','contact',2,'w','a','','2026-12-13T00:00:00Z');
		INSERT INTO operator_variable_history(project_id,key,revision,value,actor_id,created_at) VALUES('p','settings.:contact.feed',1,'quiet','a','2026-12-13T00:00:00Z');
		INSERT INTO metadata(key,value) VALUES('instance_health:branch_ci:p main','{"failed":["Go"],"pending_contact":{"head":"abc","failed":["Go"],"transition":"t"}}');
		INSERT INTO inbox_conversations(project_id,id,root_message_id) VALUES('p','c','m');
		INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at) VALUES('p','m','c','w','w',NULL,'Merged','2026-12-13T00:00:00Z');
		INSERT INTO inbox_contact_notices VALUES('p','m','queued_merge','main',7,'',1,0);
		INSERT INTO review_current_pulls(project_id,number,position,start_revision) VALUES('p',7,0,1),('p',8,1,1);
		INSERT INTO review_pull_memberships(project_id,number,start_revision,position,version_revision) VALUES('p',7,1,0,1),('p',8,1,1,1);
		INSERT INTO review_pull_versions(project_id,number,version_revision,title,state,head_sha,base_ref,base_sha,ci_state,mergeability,complete,run_count,attempt_count,recent_runs_json,latest_attempts_json)
		 VALUES('p',7,1,'Open','open',?,'main',?,'pending','unknown',0,0,0,'[]','[]'),('p',8,1,'Closed','closed',?,'main',?,'success','unknown',0,0,0,'[]','[]')`, open, base, closed, base); err != nil {
		t.Fatal(err)
	}
	db.Close()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"migrate", "--data-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("upgrade code %d: %s", code, stderr.String())
	}
	if db, err = sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite")); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := schema(db); got != baseline {
		t.Fatalf("upgraded tables differ from the baseline:\n%s\n%s", got, baseline)
	}
	var announced, notice string
	if err := db.QueryRow(`SELECT (SELECT group_concat(pull_number||' '||head_sha||' '||result,',') FROM (SELECT * FROM review_ci_results ORDER BY result)),
		(SELECT kind||' '||pull_number||' '||quiet FROM inbox_branch_notices)`).Scan(&announced, &notice); err != nil {
		t.Fatal(err)
	}
	if announced != "7 "+open+" failure,7 "+open+" success" || notice != "queued_merge 7 1" {
		t.Fatalf("announced %q, kept notice %q", announced, notice)
	}
	var roles, history, feed, pending string
	if err := db.QueryRow(`SELECT (SELECT group_concat(role||' '||revision,',') FROM (SELECT * FROM project_roles ORDER BY role)),
		(SELECT group_concat(role||' '||revision,',') FROM (SELECT * FROM project_role_history ORDER BY revision)),
		(SELECT key||'='||value FROM operator_variable_history),
		(SELECT value FROM metadata WHERE key='instance_health:branch_ci:p main')`).Scan(&roles, &history, &feed, &pending); err != nil {
		t.Fatal(err)
	}
	if roles != "coordinator 2,integrator 1" || history != "coordinator 1,coordinator 2" || feed != "settings.:coordinator.feed=quiet" ||
		pending != `{"failed":["Go"],"pending_notice":{"head":"abc","failed":["Go"],"transition":"t"}}` {
		t.Fatalf("roles %q, history %q, feed %q, pending notice %s", roles, history, feed, pending)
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
