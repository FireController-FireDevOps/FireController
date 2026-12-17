package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestSyntheticTraceRendezvous(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- waitForFixtureTrace(ctx, dir) }()
	var ready traceReady
	for {
		raw, err := os.ReadFile(filepath.Join(dir, "trace-ready"))
		if err == nil && json.Unmarshal(raw, &ready) == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	if ready.PID != os.Getpid() || ready.TID <= 0 || len(ready.Nonce) != 32 {
		t.Fatalf("bad identity %+v", ready)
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
