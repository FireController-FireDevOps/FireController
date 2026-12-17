package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type traceReady struct {
	PID        int    `json:"pid"`
	TID        int    `json:"tid"`
	Nonce      string `json:"nonce"`
	DeadlineNS int64  `json:"deadline_ns"`
}

// waitForFixtureTrace does not assert that a tracer exists. It only holds the
// synthetic runner before SQL pressure so an independent collector can pin
// the actual process before acknowledging this single attempt.
func waitForFixtureTrace(ctx context.Context, dir string) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return errors.New("missing synthetic trace readiness deadline")
	}
	var monotonic unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &monotonic); err != nil {
		return err
	}
	// Sample the raw clock first to conservatively translate the remaining
	// monotonic context budget without including publication latency.
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return context.DeadlineExceeded
	}
	ready := traceReady{os.Getpid(), syscall.Gettid(), hex.EncodeToString(nonce[:]), monotonic.Nano() + int64(remaining)}
	tmp, err := os.CreateTemp(dir, ".trace-ready-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err = json.NewEncoder(tmp).Encode(ready); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	// Publish exactly one link atomically without replacing a previous rendezvous.
	if err = unix.Renameat2(unix.AT_FDCWD, tmp.Name(), unix.AT_FDCWD,
		filepath.Join(dir, "trace-ready"), unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			fd, err := syscall.Open(filepath.Join(dir, "trace-armed"), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			f := os.NewFile(uintptr(fd), "trace-armed")
			st, err := f.Stat()
			if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
				f.Close()
				return errors.New("invalid synthetic trace acknowledgement")
			}
			value, err := io.ReadAll(io.LimitReader(f, 34))
			f.Close()
			if err != nil || string(value) != ready.Nonce+"\n" {
				return errors.New("synthetic trace nonce differs")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
				return context.DeadlineExceeded
			}
			return nil
		}
	}
}

// runOnFixtureTraceThread leaves the process leader to the launch/reap owner.
// The fixture pressure callback uses synchronous SQLite calls on the pinned
// nonleader OS thread; no matching syscall from any other thread qualifies.
func runOnFixtureTraceThread(pressure func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if syscall.Gettid() != os.Getpid() {
		pressure()
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if syscall.Gettid() == os.Getpid() {
			panic("fixture observer requires a nonleader task")
		}
		pressure()
	}()
	<-done
}
