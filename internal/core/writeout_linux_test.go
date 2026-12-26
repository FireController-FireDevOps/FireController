package core

import (
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWriteOutChunksStopsAtChunkBoundary(t *testing.T) {
	done := make(chan struct{})
	calls := 0
	sent, keepGoing, err := writeOutChunks(done, 0, 10*writeOutStep, func(offset, length int64) error {
		calls++
		if calls != 1 || offset != 0 || length != writeOutStep {
			t.Fatalf("unexpected flush after stop: call %d offset %d length %d", calls, offset, length)
		}
		close(done)
		return nil
	})
	if calls != 1 || sent != writeOutStep || keepGoing || err != nil {
		t.Fatalf("stopped flush: calls=%d sent=%d keepGoing=%t err=%v", calls, sent, keepGoing, err)
	}

	sent, keepGoing, err = writeOutChunks(done, sent, 10*writeOutStep, func(offset, length int64) error {
		t.Fatal("flush called after stop")
		return nil
	})
	if sent != writeOutStep || keepGoing || err != nil {
		t.Fatalf("already stopped flush: sent=%d keepGoing=%t err=%v", sent, keepGoing, err)
	}
}

func TestWriteOutChunksLeavesUnfinishedTail(t *testing.T) {
	done := make(chan struct{})
	var flushed int64
	sent, keepGoing, err := writeOutChunks(done, 0, 4*writeOutStep+1, func(offset, length int64) error {
		if offset != flushed || length != writeOutStep {
			t.Fatalf("unexpected flush: offset=%d length=%d", offset, length)
		}
		flushed += length
		return nil
	})
	if sent != 3*writeOutStep || flushed != sent || !keepGoing || err != nil {
		t.Fatalf("complete flush: sent=%d flushed=%d keepGoing=%t err=%v", sent, flushed, keepGoing, err)
	}
}

func TestWriteOutStopReportsWritebackFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		flushErr error
		want     error
	}{
		{"io_error", unix.EIO, unix.EIO},
		{"disk_full", unix.ENOSPC, unix.ENOSPC},
		{"unimplemented", unix.ENOSYS, nil},
		{"unsupported", unix.EOPNOTSUPP, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "snapshot")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err := file.Truncate(10 * writeOutStep); err != nil {
				t.Fatal(err)
			}
			called := make(chan struct{})
			stop := writeOutWithFlush(file, func(offset, length int64) error {
				close(called)
				return tc.flushErr
			})
			select {
			case <-called:
			case <-time.After(3 * time.Second):
				_ = stop()
				t.Fatal("write-out did not attempt a flush")
			}
			if err := stop(); !errors.Is(err, tc.want) {
				t.Fatalf("stop returned %v, want %v", err, tc.want)
			}
		})
	}
}
