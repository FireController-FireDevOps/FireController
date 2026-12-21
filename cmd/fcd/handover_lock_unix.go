//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"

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
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err == nil {
		return func() { _ = f.Close() }, false, nil
	} else if !errors.Is(err, unix.EWOULDBLOCK) {
		_ = f.Close()
		return nil, false, unsafe
	}
	// Another daemon serves from this directory. Wait in a blocking lock so
	// the handover starts the instant it exits; a cancelled wait leaves the
	// goroutine to end with the process.
	locked := make(chan error, 1)
	go func() {
		for {
			err := unix.Flock(fd, unix.LOCK_EX)
			if !errors.Is(err, unix.EINTR) {
				locked <- err
				return
			}
		}
	}()
	select {
	case err = <-locked:
		if err != nil {
			_ = f.Close()
			return nil, true, unsafe
		}
		return func() { _ = f.Close() }, true, nil
	case <-ctx.Done():
		return nil, true, core.Fail("shutdown_requested", "The daemon stopped while waiting for the previous instance.", 503)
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
