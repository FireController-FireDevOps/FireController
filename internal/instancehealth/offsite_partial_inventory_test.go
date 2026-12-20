package instancehealth

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestOffsitePartialInventoryKeepsUnseenIssueAndClearsVerifiedPeer(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := core.Open(ctx, filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := EnsureSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Write only ordinary local projection fixtures; never configure a pusher.
	mirrorDir := filepath.Join(dir, "mirrors")
	if err := os.Mkdir(mirrorDir, 0700); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(mirrorDir, "first.json"), filepath.Join(mirrorDir, "second.json")}
	m := New(db, Config{OffsiteFiles: paths})
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	write := func(i int, label, attempt string) {
		t.Helper()
		report := backuphealth.Mirror{
			Version: 1, InstanceID: db.InstanceID(), Label: label, MaxAgeSeconds: 3600,
			ObservedAt: now.Format(time.RFC3339Nano), LastSnapshotAt: now.Format(time.RFC3339Nano),
			LastAttemptAt: now.Format(time.RFC3339Nano), AttemptState: attempt,
		}
		if err := backuphealth.WriteMirror(paths[i], report); err != nil {
			t.Fatal(err)
		}
	}
	poll := func() {
		t.Helper()
		f := m.offsite(now)
		if err := db.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return reconcile(ctx, tx, now, []finding{f})
		}); err != nil {
			t.Fatal(err)
		}
	}
	state := func(label, want string) {
		t.Helper()
		var got string
		err := db.DB().QueryRowContext(ctx, "SELECT state FROM instance_health_issues WHERE kind='backup_offsite' AND subject=?", label).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("%s issue: got %q, want %q (%v)", label, got, want, err)
		}
	}
	write(0, "Backup A", "failed")
	write(1, "Backup B", "failed")
	poll()
	state("Backup A", "open")
	state("Backup B", "open")
	now = now.Add(time.Minute)
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
	write(1, "Backup B", "complete")
	poll()
	state("Backup A", "open")
	state("Backup B", "resolved")
	now = now.Add(time.Minute)
	write(0, "Backup A", "complete")
	poll()
	state("Backup A", "resolved")
}
