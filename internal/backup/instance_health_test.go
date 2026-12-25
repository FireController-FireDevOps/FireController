package backup

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestInstanceHealthStorageSurvivesBackupAndRestore(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	if err := instancehealth.EnsureSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	const stamp = "2026-12-12T00:00:00Z"
	for _, row := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO instance_health_settings VALUES(1,?,?,?)`, []any{f.project, f.principal, stamp}},
		{`INSERT INTO instance_operators VALUES(?,?)`, []any{f.project, f.worker}},
		{`INSERT INTO instance_boots VALUES('boot-fixture',?,?,1,?)`, []any{f.store.InstanceID(), stamp, stamp}},
		{`INSERT INTO instance_health_issues(
			id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,
			resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at,project_id,recipient,excluded_worker)
			VALUES ('issue-fixture','job_blocked','job-fixture','warning','open',?,?,1,'synthetic','','','',0,'','','',?,?,?)`,
			[]any{stamp, stamp, f.project, f.worker, f.worker}},
	} {
		if _, err := f.store.DB().ExecContext(ctx, row.sql, row.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := instancehealth.EnsureSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}

	bundle := restoreBundle(t, f)
	if _, err := Inspect(ctx, bundle.Path); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "restore")
	if _, err := Restore(ctx, bundle.Path, dir); err != nil {
		t.Fatal(err)
	}
	snapshot, err := openSnapshot(ctx, filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	if err := instancehealth.ValidateCatalog(ctx, snapshot, true); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"instance_health_settings", "instance_operators", "instance_boots", "instance_health_issues"} {
		query := "SELECT * FROM " + table
		if original := restoreRows(t, f.store.DB(), query); !reflect.DeepEqual(original, restoreRows(t, snapshot, query)) {
			t.Fatalf("restore changed retained rows in %s", table)
		}
	}

	mutateBundleSQL(t, bundle.Path, "DROP INDEX job_creator_event")
	_, err = Inspect(ctx, bundle.Path)
	backupCode(t, err, "backup_invalid")
	refused := filepath.Join(t.TempDir(), "refused")
	_, err = Restore(ctx, bundle.Path, refused)
	backupCode(t, err, "backup_invalid")
	if _, err := os.Lstat(refused); !os.IsNotExist(err) {
		t.Fatalf("validation created a restore directory: %v", err)
	}
}
