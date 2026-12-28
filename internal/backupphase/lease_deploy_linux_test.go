package backupphase

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWatchDeployRecognizesLinuxOFDRequest(t *testing.T) {
	path := leaseFile(t)
	release, err := Acquire(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, stop, err := WatchDeploy(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if cause := context.Cause(ctx); cause != nil {
		t.Fatal("cancelled before an actual deploy request", cause)
	}

	// The actual Linux deployment protocol takes a separate OFD write
	// lock over the first byte of the same inode, while storage flock
	// custody is still held.
	request, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer request.Close()
	region := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
	if err := unix.FcntlFlock(request.Fd(), unix.F_OFD_SETLK, &region); err != nil {
		t.Fatal(err)
	}

	select {
	case <-ctx.Done():
		if cause := context.Cause(ctx); !errors.Is(cause, ErrCancelledByDeploy) {
			t.Fatalf("unexpected cancellation cause: %v", cause)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the actual OFD deploy request was not detected")
	}

	// Cancellation asks the holder to release; the watcher must not have
	// interfered with its lock ownership.
	if other, err := TryAcquire(t.Context(), path); !errors.Is(err, ErrBusy) {
		if other != nil {
			other()
		}
		t.Fatalf("watcher affected storage lease ownership: %v", err)
	}
}
