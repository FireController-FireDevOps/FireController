package core

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// writeOut keeps a large file that another writer is growing from filling
// memory. It sends new bytes to disk as they appear and drops them from the
// page cache, so the pages a live database is read from stay cached and no
// long final flush holds up its reads. Durability still needs a Sync. The
// returned function stops it and reports any observed writeback error.
func writeOut(ctx context.Context, file *os.File) (stop func() error) {
	return writeOutWithFlush(ctx, file, func(fd int, offset, length int64) error {
		if err := unix.SyncFileRange(fd, offset, length, unix.SYNC_FILE_RANGE_WAIT_BEFORE|unix.SYNC_FILE_RANGE_WRITE|unix.SYNC_FILE_RANGE_WAIT_AFTER); err != nil {
			return err
		}
		_ = unix.Fadvise(fd, offset, length, unix.FADV_DONTNEED)
		return nil
	})
}

// A cancelled snapshot may still have one range sync stuck in the kernel.
// Bound that cost to one descriptor and goroutine. Other snapshots can use
// their mandatory final Sync without this cache optimization.
var writeOutSlot sync.Mutex

func writeOutWithFlush(ctx context.Context, file *os.File, flush func(int, int64, int64) error) (stop func() error) {
	if !writeOutSlot.TryLock() {
		return func() error { return nil }
	}
	// The worker owns a separate descriptor for the same inode. On cancellation
	// the caller can close and unlink its staging file without waiting for the
	// syscall or risking a late operation on a reused descriptor or path.
	fd, err := unix.FcntlInt(file.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		writeOutSlot.Unlock()
		return func() error { return nil }
	}
	owned := os.NewFile(uintptr(fd), file.Name())
	done, stopped := make(chan struct{}), make(chan struct{})
	var writeErr error
	go func() {
		defer close(stopped)
		defer writeOutSlot.Unlock()
		defer owned.Close()
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		var sent int64
		for {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			info, err := owned.Stat()
			if err != nil {
				writeErr = err
				return
			}
			var keepGoing bool
			sent, keepGoing, err = writeOutChunks(done, sent, info.Size(), func(offset, length int64) error {
				return flush(fd, offset, length)
			})
			if err != nil {
				// An unavailable optimization may fall back to the final Sync.
				// A writeback error may already have been consumed by the ranged
				// sync and must not be lost even if the final Sync succeeds.
				if !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EOPNOTSUPP) {
					writeErr = err
				}
				return
			}
			if !keepGoing {
				return
			}
		}
	}()
	return func() error {
		close(done)
		select {
		case <-stopped:
			return writeErr
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

const writeOutStep = 4 << 20

// writeOutChunks leaves the unfinished tail, which SQLite may still rewrite.
// Check for stop at every chunk boundary so the caller need only wait for an
// in-flight flush, not all the chunks measured at the start of this poll.
func writeOutChunks(done <-chan struct{}, sent, size int64, flush func(offset, length int64) error) (int64, bool, error) {
	for end := size - writeOutStep; end-sent >= writeOutStep; sent += writeOutStep {
		select {
		case <-done:
			return sent, false, nil
		default:
		}
		if err := flush(sent, writeOutStep); err != nil {
			return sent, false, err
		}
	}
	return sent, true, nil
}

// DropCached gives back the memory that caches a file's written pages.
func DropCached(file *os.File) { _ = unix.Fadvise(int(file.Fd()), 0, 0, unix.FADV_DONTNEED) }

// UncachedReader reads a file sequentially from its start, giving back
// consumed pages for bulk reads that would push out a live database's pages.
type UncachedReader struct {
	File      *os.File
	consumed  int64
	discarded int64
}

func (r *UncachedReader) Read(p []byte) (int, error) {
	n, err := r.File.Read(p)
	r.discardRead(n, err, func(offset, length int64) {
		_ = unix.Fadvise(int(r.File.Fd()), offset, length, unix.FADV_DONTNEED)
	})
	return n, err
}

func (r *UncachedReader) discardRead(n int, err error, discard func(offset, length int64)) {
	r.consumed += int64(n)
	if err == nil && r.consumed-r.discarded < 8<<20 {
		return
	}
	// Linux ignores partial pages for DONTNEED. Retain the unfinished page
	// and never advise a range extending into the unread portion of the file.
	page := int64(os.Getpagesize())
	end := r.consumed - r.consumed%page
	if end > r.discarded {
		discard(r.discarded, end-r.discarded)
		r.discarded = end
	}
}
