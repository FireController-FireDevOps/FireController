//go:build linux || darwin

package backupphase

import (
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"syscall"
)

func tryLock(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }
func unlock(f *os.File) error  { return unix.Flock(int(f.Fd()), unix.LOCK_UN) }
func busy(e error) bool        { return errors.Is(e, unix.EWOULDBLOCK) || errors.Is(e, unix.EAGAIN) }

func trustedParentOwner(info os.FileInfo) bool {
	state, ok := info.Sys().(*syscall.Stat_t)
	return ok && trustedUID(state.Uid, uint32(os.Geteuid()))
}

func deployRequested(f *os.File) (bool, error) {
	// GETLK detects the host's OFD write lock without taking a lock itself.
	region := unix.Flock_t{Type: unix.F_RDLCK, Whence: 0, Start: 0, Len: 1}
	err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &region)
	return region.Type == unix.F_WRLCK, err
}
