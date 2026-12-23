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
	m.mirrorReads = backuphealth.NewReads(func(path string) (backuphealth.Mirror, error) {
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
	})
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
	slow := m.mirrorReads.Start(paths[0])
	// Joins the monitor's peer read, or starts another once that one is done.
	waitCtx, cancelWait := context.WithTimeout(ctx, time.Second)
	defer cancelWait()
	if _, err := m.mirrorReads.Start(paths[1]).Wait(waitCtx); err != nil {
		t.Fatal("peer did not finish independently", err)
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
	if again := m.mirrorReads.Start(paths[0]); again != slow || starts.Load() != 1 {
		t.Fatal("retry spawned a second read for the stalled source")
	}
	releaseOnce.Do(func() { close(release) })
	if _, err := slow.Wait(waitCtx); err != nil {
		t.Fatal("released source did not finish", err)
	}
	if f := m.offsite(ctx, now); f.resolveOnly != nil || starts.Load() != 2 {
		t.Fatalf("resumed source did not join complete inventory: %+v", f)
	}
}

func TestStalledReportsNeitherHoldTheCheckNorSettleIssues(t *testing.T) {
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
	m := New(db, Config{RestoreProofFile: filepath.Join(dir, "proof"), DeployWaitFile: filepath.Join(dir, "wait"), OutsideCheckFile: filepath.Join(dir, "outside")})
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	limits := thresholds{restoreProofMaxAge: restoreProofMaxAge}
	poll := func(ctx context.Context) []finding {
		return []finding{m.restoreProof(ctx, now, limits), m.deployWait(ctx, now), m.offsite(ctx, now)}
	}
	open := func() (n int) {
		t.Helper()
		if err := db.DB().QueryRowContext(ctx, "SELECT count(*) FROM instance_health_issues WHERE state='open'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	settle := func(findings []finding) {
		t.Helper()
		if err := db.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error { return reconcile(ctx, tx, now, findings) }); err != nil {
			t.Fatal(err)
		}
	}
	settle([]finding{
		{kind: "restore_proof", ok: true, problems: []observation{{kind: "restore_proof", severity: "critical", detail: "failed"}}},
		{kind: "deploy_wait", ok: true, problems: []observation{{kind: "deploy_wait", severity: "warning", detail: "waiting"}}},
		{kind: "backup_offsite", ok: true, problems: []observation{{kind: "backup_offsite", subject: outsideCheckSubject, severity: "warning", detail: "failing"}}},
	})

	release := make(chan struct{})
	m.proofReads = backuphealth.NewReads(func(string) (backuphealth.RestoreProof, error) { <-release; return backuphealth.RestoreProof{}, nil })
	m.waitReads = backuphealth.NewReads(func(string) (backuphealth.DeployWait, error) { <-release; return backuphealth.DeployWait{}, nil })
	m.outsideReads = backuphealth.NewReads(func(string) (backuphealth.OutsideCheck, error) { <-release; return backuphealth.OutsideCheck{}, nil })
	started := time.Now()
	stalled := poll(ctx)
	close(release)
	if waited := time.Since(started); waited > 10*backuphealth.ReadBudget {
		t.Fatal("stalled reports held the check for", waited)
	}
	settle(stalled)
	if n := open(); n != 3 {
		t.Fatalf("a stalled read settled an issue: %d of 3 still open", n)
	}
	// Once the files can be read, an ended wait and check clear as usual.
	for deadline := time.Now().Add(5 * time.Second); open() != 1 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		settle(poll(ctx))
	}
	if n := open(); n != 1 {
		t.Fatalf("readable reports left %d issues, want only the restore proof", n)
	}
}
