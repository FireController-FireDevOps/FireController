package offsite

import (
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"golang.org/x/sys/unix"
)

func TestDeployStarvationDecisionKeepsBatchLock(t *testing.T) {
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

	// This implementation keeps the batch lock across phase admission.
	// No competing batch can settle the marker under a pending decision.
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
	_, err = pushBatch(t.Context(), b, configs, providers)
	wantCode(t, err, "offsite_busy")
	if stopped, err := interruptedBatch(marker); err != nil || stopped.IsZero() {
		t.Fatal("intervening attempt changed interruption", stopped, err)
	}
	request := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
	if err := unix.FcntlFlock(lease.Fd(), unix.F_OFD_SETLK, &request); err != nil {
		t.Fatal(err)
	}
	unblock()
	select {
	case result := <-got:
		if result.err != nil || len(result.result.Destinations) != len(configs) {
			t.Fatalf("starved batch did not finish: %+v %v", result.result, result.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("starved batch timed out")
	}
	for _, c := range configs {
		after := state(t, c)
		if after.LastSuccess == nil || after.LastAttempt == nil || after.LastAttempt.State != "complete" {
			t.Fatal("starved batch did not settle", after)
		}
	}
	if stopped, err := interruptedBatch(marker); err != nil || !stopped.IsZero() {
		t.Fatal("settled batch kept interruption", stopped, err)
	}
	if unlock, err := backupphase.TryAcquire(t.Context(), b.PhaseLease); err != nil {
		if !errors.Is(err, backupphase.ErrBusy) {
			t.Fatal("lease invalid", err)
		}
		t.Fatal("settled batch retained phase lease")
	} else {
		unlock()
	}
}
