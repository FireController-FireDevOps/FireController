package backup

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every backup step refuses a changed layout, whichever package owns the table.
// Only an extra lookup index is accepted for now.
func TestBackupRefusesAnyChangedSchema(t *testing.T) {
	f := newRestoreFixture(t)
	bundle := restoreBundle(t, f)
	for name, change := range map[string]string{
		"missing table":      `DROP TABLE job_checkpoints`,
		"extra table":        `CREATE TABLE unexpected(id TEXT)`,
		"extra column":       `ALTER TABLE jobs ADD COLUMN unexpected TEXT`,
		"missing index":      `DROP INDEX workers_project_name`,
		"extra unique index": `CREATE UNIQUE INDEX unexpected ON workers(project_id,name)`,
		"changed index":      `DROP INDEX workers_project_name; CREATE INDEX workers_project_name ON workers(name,project_id)`,
		"missing trigger":    `DROP TRIGGER inbox_outbox_receipt_insert`,
		"extra trigger":      `CREATE TRIGGER unexpected AFTER INSERT ON jobs BEGIN SELECT 1; END`,
		"extra view":         `CREATE VIEW unexpected AS SELECT id FROM jobs`,
		"missing stamp":      `DELETE FROM metadata WHERE key='schema:reviews'`,
		"newer stamp":        `UPDATE metadata SET value='999' WHERE key='schema:reviews'`,
		"unknown stamp":      `INSERT INTO metadata(key,value) VALUES('schema:unexpected','1')`,
		"older base version": `PRAGMA user_version=6`,
	} {
		t.Run(name, func(t *testing.T) {
			changed := cloneSealedBackupFixture(t, bundle)
			mutateBundleSQL(t, changed.Path, change)
			_, err := Inspect(t.Context(), changed.Path)
			backupCode(t, err, "backup_invalid")
			target := filepath.Join(t.TempDir(), "refused")
			_, err = Restore(t.Context(), changed.Path, target)
			backupCode(t, err, "backup_invalid")
			if _, err := os.Lstat(target); !os.IsNotExist(err) {
				t.Fatal("a refused backup left files behind", err)
			}
		})
	}
}

// Removing or changing any one object or version stamp refuses the database, so
// nothing in any package's tables, indexes, triggers or views can differ unnoticed.
func TestBackupRefusesEveryMissingOrChangedObject(t *testing.T) {
	f := newRestoreFixture(t)
	changes := map[string]string{}
	rows, err := f.store.DB().Query(`SELECT type,name,tbl_name,sql FROM sqlite_schema WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, name, table, definition string
		if err := rows.Scan(&kind, &name, &table, &definition); err != nil {
			t.Fatal(err)
		}
		drop := "DROP " + kind + " " + name
		changes["without "+kind+" "+name] = drop
		switch kind {
		case "table":
			changes["with an extra column in "+name] = "ALTER TABLE " + name + " ADD COLUMN unexpected TEXT"
			if strings.Contains(definition, "NOT NULL") {
				changes["with empty values allowed in "+name] = "UPDATE sqlite_schema SET sql=replace(sql,'NOT NULL','') WHERE name='" + name + "'"
			}
			if strings.Contains(definition, "CHECK") {
				changes["without the value checks in "+name] = "UPDATE sqlite_schema SET sql=replace(sql,'CHECK','DEFAULT') WHERE name='" + name + "'"
			}
			changes["with an extra trigger on "+name] = "CREATE TRIGGER unexpected AFTER DELETE ON " + name + " BEGIN SELECT 1; END"
			changes["with an extra unique index on "+name] = "CREATE UNIQUE INDEX unexpected ON " + name + "(length('x')) WHERE 0"
		case "index":
			changes["with a changed index "+name] = drop + "; CREATE INDEX " + name + " ON " + table + "(length('x'))"
		case "trigger":
			changes["with a changed trigger "+name] = drop + "; CREATE TRIGGER " + name + " AFTER DELETE ON jobs BEGIN SELECT 1; END"
		case "view":
			changes["with a changed view "+name] = drop + "; CREATE VIEW " + name + " AS SELECT 1 AS id"
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	stamps, err := f.store.DB().Query(`SELECT key FROM metadata WHERE key LIKE 'schema:%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer stamps.Close()
	for stamps.Next() {
		var key string
		if err := stamps.Scan(&key); err != nil {
			t.Fatal(err)
		}
		changes["without stamp "+key] = "DELETE FROM metadata WHERE key='" + key + "'"
	}
	if err := stamps.Err(); err != nil {
		t.Fatal(err)
	}
	if len(changes) < 800 {
		t.Fatal("the fixture has too few objects to prove anything", len(changes))
	}
	path := filepath.Join(restoreBundle(t, f).Path, "firecontroller.sqlite")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "copy.sqlite")
	if err := os.WriteFile(copied, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+copied+"?_pragma=foreign_keys(0)&_pragma=writable_schema(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	check := func(t *testing.T, change string) error {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(change); err != nil {
			t.Fatal(change, err)
		}
		_, err = validateSchema(t.Context(), tx, false)
		return err
	}
	if err := check(t, "SELECT 1"); err != nil {
		t.Fatal("the unchanged schema was refused", err)
	}
	// Nothing checks these yet; one comparison of the whole layout will.
	for _, name := range strings.Fields(`events_project_sequence review_adoption_obligations_list review_adoption_targets_scope
		review_checkpoint_pending review_checkpoint_project_pending review_evidence_operation
		review_finding_routes_incoming review_finding_routes_source_active review_hosted_observation_attempt
		review_round_bindings_scope review_round_operations_scope review_selections_pending
		review_selections_pending_channel review_source_refresh_ci_latest review_source_refresh_ci_target
		review_source_refresh_coalesce review_source_refresh_pending review_source_refresh_project_pending
		review_source_refresh_readiness review_source_refresh_target`) {
		delete(changes, "without index "+name)
		delete(changes, "with a changed index "+name)
	}
	for _, name := range strings.Fields(`credentials events inbox_attention inbox_contact_notices job_checklist_history job_checklists
		job_checkpoints job_history job_updates jobs metadata note_revisions notes projects
		review_adjudication_changes review_adjudication_state review_adoption_imports review_adoption_obligations
		review_adoption_resolutions review_adoption_retargets review_adoption_sources review_adoption_targets
		review_checkpoint_intents review_checkpoint_publications review_checkpoint_revisions
		review_cli_capture_releases review_cli_preflight review_execution_config review_execution_evidence
		review_execution_transitions review_finding_route_revisions review_finding_routes review_front_frames
		review_hosted_allowance_queries review_hosted_capture_releases review_hosted_observation_prunes
		review_hosted_observations review_hosted_preflight review_hosted_reply_waits review_hosted_unread_releases
		review_operation_waits review_operations review_policy_config review_round_adoptions review_round_changes
		review_round_completions review_round_controls review_round_operation_bindings review_selections
		review_snapshots review_source_refreshes review_workspace worker_host_wake_claims worker_launches
		worker_pause_history worker_pause_state worker_primary_job_history worker_primary_jobs worker_role_briefs
		worker_wake_locations`) {
		delete(changes, "with an extra unique index on "+name)
	}
	for _, name := range strings.Fields(`credential_labels credentials metadata project_watched_branches projects review_adjudication_changes
		review_adjudication_state review_adoption_imports review_adoption_obligations review_adoption_resolutions
		review_adoption_retargets review_adoption_sources review_adoption_targets review_checkpoint_intents
		review_checkpoint_publications review_checkpoint_revisions review_execution_evidence
		review_finding_route_revisions review_finding_routes review_front_frames review_hosted_observations
		review_policy_config review_round_adoptions review_round_changes review_round_completions
		review_round_controls review_round_operation_bindings review_selections review_source_refreshes`) {
		delete(changes, "with empty values allowed in "+name)
		delete(changes, "without the value checks in "+name)
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			backupCode(t, check(t, change), "backup_invalid")
		})
	}
}
