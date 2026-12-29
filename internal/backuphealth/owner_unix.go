//go:build unix

package backuphealth

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// keepOwner gives a report written by root to the owner of its directory, the
// user the controller runs as. Anyone else can only write as themselves.
func keepOwner(file *os.File, dir os.FileInfo) error {
	owner, ok := dir.Sys().(*syscall.Stat_t)
	if !ok || os.Geteuid() != 0 {
		return nil
	}
	return file.Chown(int(owner.Uid), int(owner.Gid))
}

// Probe without creating a report. Staging and renaming both need write and
// search access, even in a directory that passes the privacy check.
func canPublishIn(dir string) bool {
	return unix.Access(dir, unix.W_OK|unix.X_OK) == nil
}
