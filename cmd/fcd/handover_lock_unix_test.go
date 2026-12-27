//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Signal that acquireDaemonLock has actually entered its contended wait.
type observedLockContext struct {
	context.Context
	waiting chan struct{}
}

func (c observedLockContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestDaemonLockCancellationLeavesNoWaiter(t *testing.T) {
	dir := t.TempDir()
	release, waited, err := acquireDaemonLock(t.Context(), dir)
	if err != nil || waited {
		t.Fatalf("initial lock: waited=%v err=%v", waited, err)
	}
	defer release()

	// On Linux, count this inode's open handles while the first owner still
	// holds it. A cancelled waiter must not keep its handle until handover.
	path := filepath.Join(dir, daemonLockName)
	original, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	countHandles := func() int {
		t.Helper()
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, entry := range entries {
			info, err := os.Stat(filepath.Join("/proc/self/fd", entry.Name()))
			if err == nil && os.SameFile(original, info) {
				n++
			}
		}
		return n
	}
	if runtime.GOOS == "linux" && countHandles() != 1 {
		t.Fatal("first owner should have exactly one lock handle")
	}

	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := observedLockContext{Context: base, waiting: make(chan struct{}, 1)}
	type result struct {
		release func()
		waited  bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		release, waited, err := acquireDaemonLock(ctx, dir)
		done <- result{release, waited, err}
	}()
	select {
	case <-ctx.waiting:
	case <-time.After(time.Second):
		t.Fatal("waiter did not enter contended lock wait")
	}
	cancel()
	select {
	case got := <-done:
		if got.release != nil {
			got.release()
		}
		var failure *core.Error
		if got.release != nil || !got.waited || !errors.As(got.err, &failure) || failure.Code != "shutdown_requested" {
			t.Fatalf("cancelled lock: waited=%v err=%v", got.waited, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation waited for the prior daemon to release")
	}
	if runtime.GOOS == "linux" && countHandles() != 1 {
		t.Fatal("cancelled waiter still owns an open lock handle")
	}
	if !daemonLockHeld(dir) {
		t.Fatal("cancelling a waiter released the current owner's lock")
	}

	// A valid successor, unlike the cancelled waiter, gets the same inode
	// after handover and then releases it for the next daemon.
	nextBase, nextCancel := context.WithCancel(t.Context())
	defer nextCancel()
	nextCtx := observedLockContext{Context: nextBase, waiting: make(chan struct{}, 1)}
	next := make(chan result, 1)
	go func() {
		release, waited, err := acquireDaemonLock(nextCtx, dir)
		next <- result{release, waited, err}
	}()
	// Keep the old owner's descriptor until the successor is waiting.
	select {
	case <-nextCtx.waiting:
	case <-time.After(time.Second):
		t.Fatal("successor did not enter contended lock wait")
	}
	release()
	select {
	case got := <-next:
		if got.release != nil {
			defer got.release()
		}
		if got.err != nil || got.release == nil || !got.waited || !daemonLockHeld(dir) {
			t.Fatalf("successor lock: waited=%v err=%v", got.waited, got.err)
		}
		got.release()
	case <-time.After(time.Second):
		t.Fatal("successor could not acquire the daemon lock")
	}
	if daemonLockHeld(dir) {
		t.Fatal("lock stayed held after the successor released it")
	}
	if final, err := os.Stat(path); err != nil || !os.SameFile(original, final) {
		t.Fatalf("handover did not keep the same lock inode: %v", err)
	}
}
