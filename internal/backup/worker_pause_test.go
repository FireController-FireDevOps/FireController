package backup

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRetainedWorkerPauseHistoryReadsWithoutMutation(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	path := "/api/v1/projects/" + f.project + "/workers/" + f.worker + "/pause"
	f.request(t, "PUT", path, map[string]any{"expected_revision": 0, "paused": true, "reason": "Synthetic pause"})
	f.request(t, "PUT", path, map[string]any{"expected_revision": 1, "paused": false, "reason": ""})
	before := backupRows(t, f.store.DB())
	tx, err := f.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := validateSchema(ctx, tx, false); err != nil {
		t.Fatal("ordinary retained pause history was not on the current catalog", err)
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM worker_pause_history WHERE project_id=? AND worker_id=?`, f.project, f.worker).Scan(&count); err != nil || count != 2 {
		t.Fatal("fixture did not retain both pause revisions", count, err)
	}
	for index, want := range []struct {
		paused bool
		reason string
	}{{true, "Synthetic pause"}, {false, ""}} {
		var paused bool
		var reason string
		err := tx.QueryRowContext(ctx, `SELECT paused,reason FROM worker_pause_history
			WHERE project_id=? AND worker_id=? AND revision=?`, f.project, f.worker, index+1).Scan(&paused, &reason)
		if err != nil || paused != want.paused || reason != want.reason {
			t.Fatalf("unexpected ordinary pause revision %d: paused=%t, reason=%q, err=%v", index+1, paused, reason, err)
		}
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, backupRows(t, f.store.DB())) {
		t.Fatal("read-only pause verification changed retained rows")
	}
}

func TestWorkerPauseBackupRoundTripPreservesCoordination(t *testing.T) {
	f := newRestoreFixture(t)
	base := "/api/v1/projects/" + f.project + "/workers/" + f.worker
	job := restoreRows(t, f.store.DB(), `SELECT id FROM jobs LIMIT 1`)[0][0].(string)
	f.request(t, "PUT", base+"/primary-job", map[string]any{"expected_revision": 0, "job_id": job})
	for revision, state := range []struct {
		paused bool
		reason string
	}{{true, "Private pause <literal> 雪\n\t"}, {true, "Corrected reason"}, {false, ""}, {true, "Retained pause"}} {
		f.request(t, "PUT", base+"/pause", map[string]any{"expected_revision": revision, "paused": state.paused, "reason": state.reason})
	}
	tables := []string{"worker_pause_state", "worker_pause_history", "worker_primary_jobs", "worker_primary_job_history", "jobs", "job_history", "job_checkpoints", "job_updates", "job_checklists", "job_checklist_history", "inbox_messages", "inbox_recipient_state", "review_policy_config", "review_execution_config", "review_operations", "review_attempt_versions", "review_attempt_memberships", "review_current_attempts", "receipts", "events"}
	original := map[string][][]any{}
	for _, table := range tables {
		original[table] = restoreRows(t, f.store.DB(), `SELECT * FROM `+table)
	}
	bundle, err := Create(t.Context(), f.store, f.dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	immutable := restoreTree(t, bundle.Path)
	if _, err = Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal("jobs5 inspect", err)
	}
	destination := filepath.Join(t.TempDir(), "restored")
	result, err := Restore(t.Context(), bundle.Path, destination)
	if err != nil {
		t.Fatal("jobs5 restore", err)
	}
	if result.State != "inactive" || result.InstanceID == f.store.InstanceID() {
		t.Fatal(result)
	}
	for _, table := range tables {
		if !reflect.DeepEqual(original[table], generationRead(t, destination, `SELECT * FROM `+table)) {
			t.Fatal("restore rewrote pause or unrelated coordination", table)
		}
		if !reflect.DeepEqual(original[table], restoreRows(t, f.store.DB(), `SELECT * FROM `+table)) {
			t.Fatal("backup mutated source", table)
		}
	}
	if got := generationRead(t, destination, `SELECT count(*) FROM credentials WHERE revoked=0`)[0][0].(int64); got != 0 {
		t.Fatal("restored credentials revived", got)
	}
	if !reflect.DeepEqual(immutable, restoreTree(t, bundle.Path)) {
		t.Fatal("immutable bundle mutated")
	}
}
