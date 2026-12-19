package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

func TestSyntheticTraceRendezvous(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		var before unix.Timespec
		if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &before); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		done := make(chan error, 1)
		pinnedTID := make(chan int, 1)
		go runOnFixtureTraceThread(func() {
			pinnedTID <- syscall.Gettid()
			done <- waitForFixtureTrace(ctx, dir)
		})
		synctest.Wait()
		var ready traceReady
		raw, err := os.ReadFile(filepath.Join(dir, "trace-ready"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &ready); err != nil {
			t.Fatal(err)
		}
		wantTID := <-pinnedTID
		if wantTID <= 0 || wantTID == os.Getpid() || ready.PID != os.Getpid() || ready.TID != wantTID || len(ready.Nonce) != 32 {
			t.Fatalf("bad identity %+v", ready)
		}
		var after unix.Timespec
		if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &after); err != nil {
			t.Fatal(err)
		}
		if ready.DeadlineNS < before.Nano()+int64(time.Second) || ready.DeadlineNS > after.Nano()+int64(time.Second) {
			t.Fatalf("readiness deadline outside monotonic publication interval: %d", ready.DeadlineNS)
		}
		select {
		case <-done:
			t.Fatal("exited without acknowledgment")
		default:
		}
		tmp := filepath.Join(dir, "ack")
		if err := os.WriteFile(tmp, []byte(ready.Nonce+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, "trace-armed")); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestSyntheticTraceThreadIsNotProcessLeader(t *testing.T) {
	var tid int
	runOnFixtureTraceThread(func() { tid = syscall.Gettid() })
	if tid <= 0 || tid == os.Getpid() {
		t.Fatalf("invalid fixture TID %d", tid)
	}
}

func TestSyntheticTraceRendezvousNeverReplacesPriorReady(t *testing.T) {
	dir := t.TempDir()
	ready := filepath.Join(dir, "trace-ready")
	if err := os.WriteFile(ready, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitForFixtureTrace(ctx, dir); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected collision refusal, got %v", err)
	}
	data, err := os.ReadFile(ready)
	if err != nil || string(data) != "previous" {
		t.Fatalf("prior ready changed: %q, %v", data, err)
	}
}

func TestSyntheticTraceRendezvousExpiredBeforePublication(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := waitForFixtureTrace(ctx, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected expired readiness refusal, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "trace-ready")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired fixture published trace-ready: %v", err)
	}
}

func TestSyntheticTraceRendezvousExpiresAfterReadyWithoutAck(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- waitForFixtureTrace(ctx, dir) }()
		synctest.Wait()
		var ready traceReady
		raw, err := os.ReadFile(filepath.Join(dir, "trace-ready"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &ready); err != nil || len(ready.Nonce) != 32 {
			t.Fatalf("invalid readiness before ACK: %v", err)
		}
		// No trace-armed publication: the bubble advances only its fake clock.
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline without ACK, got %v", err)
		}
	})
}
