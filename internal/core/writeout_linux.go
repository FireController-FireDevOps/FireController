package core

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// writeOut keeps a large file that another writer is growing from filling
// memory. It sends new bytes to disk as they appear and drops them from the
// page cache, so the pages a live database is read from stay cached and no
// long final flush holds up its reads. Durability still needs a Sync. The
// returned function stops it.
func writeOut(file *os.File) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		var sent int64
		for {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			info, err := file.Stat()
			if err != nil {
				return
			}
			// Leave the unfinished tail, which SQLite may still rewrite.
			const step = 4 << 20
			for end := info.Size() - step; end-sent >= step; sent += step {
				if unix.SyncFileRange(int(file.Fd()), sent, step, unix.SYNC_FILE_RANGE_WAIT_BEFORE|unix.SYNC_FILE_RANGE_WRITE|unix.SYNC_FILE_RANGE_WAIT_AFTER) != nil {
					return
				}
				_ = unix.Fadvise(int(file.Fd()), sent, step, unix.FADV_DONTNEED)
			}
		}
	}()
	return func() { close(done); <-stopped }
}

// DropCached gives back the memory that caches a file's written pages.
func DropCached(file *os.File) { _ = unix.Fadvise(int(file.Fd()), 0, 0, unix.FADV_DONTNEED) }

// UncachedReader reads a file from its start without leaving it in the page
// cache, for bulk reads that would push out a live database's pages.
type UncachedReader struct {
	File *os.File
	read int
}

func (r *UncachedReader) Read(p []byte) (int, error) {
	n, err := r.File.Read(p)
	if r.read += n; err != nil || r.read >= 8<<20 {
		DropCached(r.File)
		r.read = 0
	}
	return n, err
}
