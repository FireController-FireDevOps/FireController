package instancehealth

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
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
		f := m.offsite(ctx, now)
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
	// Another attempt starting is not a recovery.
	write(0, "Backup A", "running")
	poll()
	state("Backup A", "open")
	now = now.Add(time.Minute)
	write(0, "Backup A", "complete")
	poll()
	state("Backup A", "resolved")
}

func TestOffsiteStallKeepsPeerAndReusesPendingRead(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := core.Open(ctx, filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	paths := []string{filepath.Join(dir, "slow"), filepath.Join(dir, "peer")}
	m := New(db, Config{OffsiteFiles: paths})
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	timestamp, instance := now.Format(time.RFC3339Nano), db.InstanceID()

	started, release, peerRead := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var starts atomic.Int32
	var releaseOnce, peerOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	m.readOffsiteMirror = func(path string) (backuphealth.Mirror, error) {
		label := "Healthy peer"
		if path == paths[0] {
			if starts.Add(1) == 1 {
				close(started)
				<-release
			}
			label = "Recovered source"
		} else {
			peerOnce.Do(func() { close(peerRead) })
		}
		return backuphealth.Mirror{
			Version: 1, InstanceID: instance, Label: label, MaxAgeSeconds: 3600,
			ObservedAt: timestamp, LastSnapshotAt: timestamp, LastAttemptAt: timestamp, AttemptState: "complete",
		}, nil
	}
	done := make(chan finding, 1)
	pollCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { done <- m.offsite(pollCtx, now) }()
	for _, signal := range []<-chan struct{}{started, peerRead} {
		select {
		case <-signal:
		case <-time.After(time.Second):
			t.Fatal("offsite reads did not start independently")
		}
	}
	slow := m.startOffsiteRead(paths[0])
	m.offsiteMu.Lock()
	peer := m.offsiteReads[paths[1]]
	m.offsiteMu.Unlock()
	select {
	case <-peer.done:
	case <-time.After(time.Second):
		t.Fatal("peer did not finish independently")
	}
	cancel()
	select {
	case f := <-done:
		if len(f.resolveOnly) != 1 || !f.resolveOnly["Healthy peer"] {
			t.Fatalf("unavailable source hid verified peer: %+v", f)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not release the monitor from the stalled read")
	}
	if again := m.startOffsiteRead(paths[0]); again != slow || starts.Load() != 1 {
		t.Fatal("retry spawned a second read for the stalled source")
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case <-slow.done:
	case <-time.After(time.Second):
		t.Fatal("released source did not finish")
	}
	if f := m.offsite(ctx, now); f.resolveOnly != nil || starts.Load() != 2 {
		t.Fatalf("resumed source did not join complete inventory: %+v", f)
	}
}
