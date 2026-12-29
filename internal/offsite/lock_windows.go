package offsite

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func crossDeviceLink(err error) bool {
	return errors.Is(err, windows.ERROR_NOT_SAME_DEVICE) || errors.Is(err, syscall.EXDEV)
}

func lock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}
func unlock(f *os.File) error {
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &windows.Overlapped{})
}
func processGroup(cmd *exec.Cmd) {}

// Windows cannot pass extra files to a child.
func inheritCustody(*exec.Cmd, *os.File) {}

// Windows exposes no terminating signal. Rely on the successful Kill callback.
func killedByCancellation(*exec.ExitError) bool { return true }
