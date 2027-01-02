//go:build linux || darwin

package reviewprocess

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const sharedLoginLeaseName = ".firecontroller-review-login.lock"

func ownedHomeDirectory(info os.FileInfo) bool {
	if !info.IsDir() {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && owner.Uid == uint32(os.Geteuid())
}

// Check ownership before changing a directory, and change only the verified
// directory descriptor. The requested mode never grants group or other access.
func makeOwnedHomeDirectoryPrivate(path string) error {
	before, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !ownedHomeDirectory(before) {
		return os.ErrInvalid
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		_ = unix.Close(fd)
		return os.ErrInvalid
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !ownedHomeDirectory(opened) || !os.SameFile(before, opened) {
		return os.ErrInvalid
	}
	if err := f.Chmod(0o700); err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !ownedHomeDirectory(current) || !os.SameFile(opened, current) || current.Mode().Perm() != 0o700 {
		return os.ErrInvalid
	}
	return nil
}

// The configured HOME is trusted. Cooperating runners retain the same empty
// lease file in that HOME; never unlink it, even on exit or cancellation.
// The lock serializes writeback, not child execution or operator file changes.
func acquireSharedLoginLease(home string) (func(), error) {
	if err := ensureHomeDirectories(home); err != nil {
		return nil, err
	}
	path := filepath.Join(home, sharedLoginLeaseName)
	flags := unix.O_RDWR | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open(path, flags|unix.O_CREAT|unix.O_EXCL, 0600)
	created := err == nil
	if errors.Is(err, unix.EEXIST) {
		fd, err = unix.Open(path, flags, 0)
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		_ = unix.Close(fd)
		return nil, os.ErrInvalid
	}
	valid := func() bool {
		opened, err := f.Stat()
		if err != nil || !opened.Mode().IsRegular() || opened.Mode().Perm()&0077 != 0 {
			return false
		}
		owner, ok := opened.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != uint32(os.Geteuid()) || owner.Nlink != 1 {
			return false
		}
		current, err := os.Lstat(path)
		return err == nil && os.SameFile(opened, current)
	}
	if !valid() {
		_ = f.Close()
		return nil, os.ErrInvalid
	}
	if created {
		if err := f.Chmod(0600); err != nil {
			_ = f.Close()
			return nil, err
		}
		if !valid() {
			_ = f.Close()
			return nil, os.ErrInvalid
		}
	}
	until := time.Now().Add(400 * time.Millisecond)
	for {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			if valid() {
				return func() { _ = f.Close() }, nil
			}
			err = os.ErrInvalid
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) || !time.Now().Before(until) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = f.Close()
	return nil, err
}
