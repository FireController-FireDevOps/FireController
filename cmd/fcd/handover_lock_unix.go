//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"golang.org/x/sys/unix"
)

// acquireDaemonLock blocks until this process owns the data directory or ctx
// ends. waited reports whether another daemon held the lock when we asked.
// The file is never unlinked: a successor must lock the same inode. Process
// exit also releases it; release exists for in-process restarts and tests.
func acquireDaemonLock(ctx context.Context, dataDir string) (release func(), waited bool, err error) {
	unsafe := core.Fail("storage_unavailable", "The daemon lock file is unavailable or unsafe.", 500)
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, false, unsafe
	}
	path := filepath.Join(dataDir, daemonLockName)
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, false, unsafe
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, false, unsafe
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !ok || owner.Uid != uint32(os.Geteuid()) {
		_ = f.Close()
		return nil, false, unsafe
	}
	shutdown := core.Fail("shutdown_requested", "The daemon stopped while waiting for the previous instance.", 503)
	// Never leave a syscall waiting on an unowned descriptor after cancellation.
	// A short nonblocking retry interval keeps handover prompt without retaining
	// a goroutine or waiting for the old daemon to exit before releasing the fd.
	const lockRetry = 10 * time.Millisecond
	for {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			if ctx.Err() != nil {
				_ = f.Close()
				return nil, waited, shutdown
			}
			return func() { _ = f.Close() }, waited, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			_ = f.Close()
			return nil, waited, unsafe
		}
		waited = waited || errors.Is(err, unix.EWOULDBLOCK)
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, waited, shutdown
		case <-time.After(lockRetry):
		}
	}
}

// daemonLockHeld reports whether another daemon serves from this directory.
func daemonLockHeld(dataDir string) bool {
	fd, err := unix.Open(filepath.Join(dataDir, daemonLockName), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	return errors.Is(unix.Flock(fd, unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK)
}
