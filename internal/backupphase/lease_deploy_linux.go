package backupphase

import (
	"os"

	"golang.org/x/sys/unix"
)

func deployRequested(f *os.File) (bool, error) {
	// On Linux, GETLK detects the host's separate OFD write lock without taking a lock itself.
	region := unix.Flock_t{Type: unix.F_RDLCK, Whence: 0, Start: 0, Len: 1}
	err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &region)
	return region.Type == unix.F_WRLCK, err
}
