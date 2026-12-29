package offsite

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"golang.org/x/sys/unix"
)

func TestDeployRechecksStarvationAfterInterveningBatch(t *testing.T) {
	_, b, configs, providers := batchFixture(t)
	b.PhaseLease = batchTestLeasePath(t)
	lease, err := os.OpenFile(b.PhaseLease, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if err := os.Mkdir(b.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	marker := canonicalBatchWorkspaceOwner(b, configs)
	now := time.Now()
	if err := writeJSON(interruptionPath(marker), now.Add(-offsiteStarvationBound-time.Minute).UTC()); err != nil {
		t.Fatal(err)
	}

	// The initial decision reads an old marker and an empty destination
	// ledger after releasing the batch mutation lock. Pause that decision
	// while another real batch (with synthetic transports) settles the work.
	entered, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	var paused atomic.Bool
	originalNow := batchNow
	batchNow = func() time.Time {
		if paused.CompareAndSwap(false, true) {
			close(entered)
			<-resume
		}
		return now
	}
	type outcome struct {
		result BatchResult
		err    error
	}
	finished := make(chan struct{})
	got := make(chan outcome, 1)
	go func() {
		defer close(finished)
		result, err := pushBatch(t.Context(), b, configs, providers)
		got <- outcome{result, err}
	}()
	t.Cleanup(func() {
		unblock()
		<-finished
		batchNow = originalNow
	})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("initial batch did not reach starvation decision")
	}
	if result, err := pushBatch(t.Context(), b, configs, providers); err != nil || len(result.Destinations) != len(configs) {
		t.Fatalf("intervening batch did not settle: %+v %v", result, err)
	}
	if stopped, err := interruptedBatch(marker); err != nil || !stopped.IsZero() {
		t.Fatal("intervening batch did not clear interruption", stopped, err)
	}
	before := make([]Status, len(configs))
	for i, c := range configs {
		before[i] = state(t, c)
		if before[i].LastSuccess == nil || before[i].LastAttempt == nil || before[i].LastAttempt.State != "complete" {
			t.Fatal("intervening batch did not save successful transfer", before[i])
		}
	}
	request := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
	if err := unix.FcntlFlock(lease.Fd(), unix.F_OFD_SETLK, &request); err != nil {
		t.Fatal(err)
	}
	unblock()
	select {
	case result := <-got:
		if result.err != nil || result.result.State != backupphase.CancelledByDeploy || len(result.result.Destinations) != 0 {
			t.Fatalf("stale starvation exemption ignored deploy: %+v %v", result.result, result.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rechecked batch did not yield to deploy")
	}
	for i, c := range configs {
		after := state(t, c)
		if after.LastSuccess == nil || after.LastAttempt == nil || *after.LastSuccess != *before[i].LastSuccess || *after.LastAttempt != *before[i].LastAttempt {
			t.Fatal("stale batch changed settled ledger", after)
		}
	}
	if stopped, err := interruptedBatch(marker); err != nil || stopped.IsZero() {
		t.Fatal("fresh cancellation did not record interruption", stopped, err)
	}
	if unlock, err := backupphase.TryAcquire(t.Context(), b.PhaseLease); err != nil {
		if !errors.Is(err, backupphase.ErrBusy) {
			t.Fatal("lease invalid", err)
		}
		t.Fatal("cancelled batch retained phase lease")
	} else {
		unlock()
	}
}

func TestFirstCopySkippedVersusCancelledByDeploy(t *testing.T) {
	_, _, configs, _ := batchFixture(t)
	c := configs[0]
	if err := os.MkdirAll(c.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if starvedByDeploys(configs, now) || !starvedByDeploys(configs, now.Add(-offsiteStarvationBound-time.Second)) {
		t.Fatal("a skipped first copy should use the first batch interruption time")
	}
	s := state(t, c)
	stamp := now.Format(time.RFC3339Nano)
	s.LastAttempt = &Attempt{State: backupphase.CancelledByDeploy, StartedAt: stamp, FinishedAt: stamp}
	if err := writeJSON(filepath.Join(c.StateDir, "offsite.json"), s); err != nil {
		t.Fatal(err)
	}
	if !starvedByDeploys(configs, time.Time{}) {
		t.Fatal("a cancelled first copy should receive an uninterrupted retry immediately")
	}
}
