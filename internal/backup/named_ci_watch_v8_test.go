package backup

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestNamedCIWatchV8CatalogAndBackupPreserveExistingRows(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	if err := ValidateSource(ctx, f.dir); err != nil {
		t.Fatalf("pre-watch source rejected: %v", err)
	}
	old := restoreBundle(t, f)
	if _, err := Inspect(ctx, old.Path); err != nil {
		t.Fatalf("pre-watch backup rejected: %v", err)
	}
	if err := core.EnsureNamedCIWatchSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := f.store.DB().QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 8 {
		t.Fatalf("base schema version = %d: %v", version, err)
	}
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
	if err := core.EnsureNamedCIWatchSchema(ctx, f.store); err != nil {
		t.Fatalf("current domain refused on revalidation: %v", err)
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
	if err := core.EnsureNamedCIWatchSchema(ctx, database); err != nil {
		t.Fatal(err)
	}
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

func TestNamedCIWatchV8CatalogRejectsUnstampedOrPartialLayouts(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		installed    bool
	}{
		{"unstamped reserved name", "CREATE INDEX named_ci_watch_pending ON workers(id)", false},
		{"missing index", "DROP INDEX named_ci_watch_pending", true},
		{"extra index", "CREATE INDEX named_ci_watch_other ON named_ci_watches(worker_id)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newRestoreFixture(t)
			if tc.installed {
				if err := core.EnsureNamedCIWatchSchema(ctx, f.store); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.store.DB().Exec(tc.change); err != nil {
				t.Fatal(err)
			}
			backupCode(t, core.EnsureNamedCIWatchSchema(ctx, f.store), "schema_invalid")
			backupCode(t, ValidateSource(ctx, f.dir), "backup_invalid")
		})
	}
}
