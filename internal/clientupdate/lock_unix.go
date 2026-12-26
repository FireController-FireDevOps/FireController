//go:build unix

package clientupdate

import (
	"os"
	"path/filepath"
	"syscall"
)

const supported = true

// lock takes this installation's update lock without waiting. The kernel drops
// it when the process ends, so an interrupted update never blocks the next.
func (i Installation) lock() (release func(), held bool, err error) {
	return i.lockFile(".update.lock")
}

func (i Installation) lockFile(name string) (release func(), held bool, err error) {
	file, err := os.OpenFile(filepath.Join(i.Root, name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() { _ = file.Close() }, true, nil
}

// syncDisk asks the OS to flush the unpacked release before publication and
// selection. It is best effort, not a power-loss durability guarantee.
func syncDisk() { syscall.Sync() }
