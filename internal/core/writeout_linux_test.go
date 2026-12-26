package core

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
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
			stop := writeOutWithFlush(t.Context(), file, func(fd int, offset, length int64) error {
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

func TestUncachedReaderDiscardsOnlyConsumedPages(t *testing.T) {
	const batch = 8 << 20
	page := os.Getpagesize()
	var r UncachedReader
	type cacheRange struct{ offset, length int64 }
	var ranges []cacheRange
	discard := func(offset, length int64) {
		ranges = append(ranges, cacheRange{offset, length})
	}
	check := func(want ...cacheRange) {
		t.Helper()
		if len(ranges) != len(want) {
			t.Fatalf("discarded ranges %v, want %v", ranges, want)
		}
		for i := range want {
			if ranges[i] != want[i] {
				t.Fatalf("discarded ranges %v, want %v", ranges, want)
			}
		}
	}
	// A short read across the batch boundary must not evict the unfinished
	// page, much less the unread remainder of the file.
	r.discardRead(batch-1, nil, discard)
	check()
	r.discardRead(2, nil, discard)
	first := cacheRange{0, batch}
	check(first)

	// Data arriving together with an error still counts as consumed. Only
	// full pages can be given back, including bytes retained by prior reads.
	r.discardRead(page+13, errors.New("read error"), discard)
	second := cacheRange{batch, int64(page)}
	check(first, second)
	r.discardRead(0, io.EOF, discard)
	check(first, second)

	// The earlier partial page is not lost if reading resumes; repeated EOF
	// must never issue a zero-length whole-file discard.
	r.discardRead(page-14, io.EOF, discard)
	third := cacheRange{batch + int64(page), int64(page)}
	check(first, second, third)
	r.discardRead(0, io.EOF, discard)
	check(first, second, third)
}

func TestSnapshotCancellationDoesNotWaitForStalledWriteOut(t *testing.T) {
	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "source"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stage := filepath.Join(t.TempDir(), "stage")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(stage, "snapshot")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- snapshotDatabase(ctx, store.DB(), path, func(ctx context.Context, file *os.File) func() error {
			if err := file.Truncate(2 * writeOutStep); err != nil {
				return func() error { return err }
			}
			stop := writeOutWithFlush(ctx, file, func(fd int, _, _ int64) error {
				close(entered)
				<-release
				var info unix.Stat_t
				if err := unix.Fstat(fd, &info); err != nil || info.Nlink != 0 {
					t.Errorf("flush lost ownership of the unlinked file: nlink=%d err=%v", info.Nlink, err)
				}
				return unix.EIO
			})
			<-ctx.Done()
			return stop
		})
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		cancel()
		close(release)
		<-result
		t.Fatal("flush never started")
	}
	defer func() {
		writeOutSlot.Lock()
		writeOutSlot.Unlock()
	}()
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Error("cancelled snapshot succeeded")
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Error("cancelled snapshot left a staging file", err)
		}
		close(release)
	case <-time.After(time.Second):
		close(release)
		<-result
		t.Fatal("cancelled snapshot waited on a stalled flush")
	}
}
