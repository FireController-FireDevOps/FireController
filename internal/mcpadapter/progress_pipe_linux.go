//go:build linux

package mcpadapter

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// Linux procfs reopens a pipe on a separate file description, unlike Dup or
// F_SETFL on the inherited descriptor, which would change the external host's
// blocking mode as well. If procfs or deadline support is absent, fail closed.
func reopenProgressPipe(output *os.File) *os.File {
	original, err := output.Stat()
	if err != nil || original.Mode()&os.ModeNamedPipe == 0 {
		return nil
	}
	file, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", output.Fd()), os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	info, err := file.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 || !os.SameFile(original, info) ||
		file.SetWriteDeadline(time.Time{}) != nil {
		_ = file.Close()
		return nil
	}
	return file
}
