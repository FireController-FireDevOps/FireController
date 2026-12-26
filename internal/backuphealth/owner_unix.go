//go:build unix

package backuphealth

import (
	"os"
	"syscall"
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
