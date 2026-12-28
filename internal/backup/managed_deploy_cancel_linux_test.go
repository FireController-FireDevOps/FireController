package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"golang.org/x/sys/unix"
)

func TestDeployCancelsManagedCreationAndKeepsPreviousSuccess(t *testing.T) {
	f := newRestoreFixture(t)
	// Distinguish the deploy retry from the ordinary interval in the persisted
	// schedule. Construct the real manager with this interval before its first attempt.
	manager, err := NewManager(f.store, f.dir, ScheduleConfig{
		Destination: filepath.Join(t.TempDir(), "managed"),
		Interval:    5 * time.Minute,
		Keep:        2,
	})
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	// The lease needs a private directory; TempDir's mode follows the umask.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	manager.phaseLease = filepath.Join(dir, "phase.lock")
	lease, err := os.OpenFile(manager.phaseLease, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := manager.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, err := ReadStatus(t.Context(), f.dir)
	if err != nil || before.LastSuccess == nil {
		t.Fatal(before, err)
	}
	// Use one captured clock for cancellation and the retry calculation, rather
	// than weakening the exact expected time with time.Now() after the attempt.
	fixedNow := time.Now().UTC()
	manager.now = func() time.Time { return fixedNow }
	started := make(chan struct{})
	manager.create = func(ctx context.Context, _ *core.Store, _, _ string) (createdBundle, error) {
		close(started)
		<-ctx.Done()
		return createdBundle{}, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- manager.attempt(ctx) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("managed creation did not start")
	}
	region := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
	if err := unix.FcntlFlock(lease.Fd(), unix.F_OFD_SETLK, &region); err != nil {
		t.Fatal(err)
	}
	unlock, err := backupphase.Acquire(ctx, manager.phaseLease)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	select {
	case err := <-done:
		if !errors.Is(err, errDeployCancelled) {
			t.Fatalf("normal cancellation failed: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("managed creation did not settle")
	}
	after, err := ReadStatus(ctx, f.dir)
	if err != nil || after.LastAttempt.State != backupphase.CancelledByDeploy || after.LastAttempt.Reason != "" ||
		after.State != "scheduled" || *after.LastSuccess != *before.LastSuccess {
		t.Fatalf("wrong managed cancellation record: %+v %v", after, err)
	}
	// The cancelled copy is still due: it runs again within a minute, not a
	// whole interval later.
	if next, err := time.Parse(time.RFC3339Nano, after.NextAttemptAt); err != nil || !next.Equal(fixedNow.Add(deployRetryDelay)) {
		t.Fatalf("cancelled backup did not schedule the exact deploy retry: got %q, want %s: %v", after.NextAttemptAt, fixedNow.Add(deployRetryDelay), err)
	}
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	healthRecord, err := ReadHealthRecord(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if health := backuphealth.Local(healthRecord, f.store.InstanceID(), time.Now()); health.State != "healthy" {
		t.Fatalf("normal cancellation raised an unhealthy status: %+v", health)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	manager.create = manager.createRecorded
	if err := manager.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	if latest, err := ReadStatus(t.Context(), f.dir); err != nil || latest.LastAttempt.State != "complete" || latest.LastSuccess.ID == before.LastSuccess.ID {
		t.Fatalf("next managed backup did not complete: %+v %v", latest, err)
	}
}
