package backup

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestNamedCIWatchBackupPreservesRows(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	var credential string
	if err := f.store.DB().QueryRow("SELECT id FROM credentials WHERE is_admin=0").Scan(&credential); err != nil {
		t.Fatal(err)
	}
	const expires = "2026-12-19T00:00:00.000000000Z"
	const row = "ci_watch_11111111111111111111111111111111"
	if _, err := f.store.DB().Exec(`INSERT INTO named_ci_watches(id,instance_id,project_id,worker_id,credential_id,identity_json,expires_at)
VALUES(?,?,?,?,?,'{}',?)`, row, f.store.InstanceID(), f.project, f.worker, credential, expires); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSource(ctx, f.dir); err != nil {
		t.Fatalf("current domain refused by source preflight: %v", err)
	}
	current := restoreBundle(t, f)
	destination := filepath.Join(t.TempDir(), "restore")
	if _, err := Restore(ctx, current.Path, destination); err != nil {
		t.Fatalf("restore refused additive domain: %v", err)
	}
	database, err := core.Open(ctx, destination)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var instance, project, worker, until, identity string
	if err := database.DB().QueryRow(`SELECT instance_id,project_id,worker_id,expires_at,identity_json FROM named_ci_watches WHERE id=?`, row).Scan(&instance, &project, &worker, &until, &identity); err != nil {
		t.Fatal(err)
	}
	if instance != f.store.InstanceID() || instance == database.InstanceID() || project != f.project || worker != f.worker || until != expires || identity != "{}" {
		t.Fatalf("restored query changed retained ownership or identity: %s %s %s %s %s", instance, project, worker, until, identity)
	}
	var body string
	if err := database.DB().QueryRow(`SELECT body FROM inbox_messages WHERE project_id=? AND body=?`, f.project, "Retained message with literal <text>").Scan(&body); err != nil {
		t.Fatalf("existing inbox row not retained: %v", err)
	}
}
