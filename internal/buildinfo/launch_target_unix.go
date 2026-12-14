//go:build unix

package buildinfo

import (
	"os"
	"syscall"
)

func openLaunchTarget(path string) (*os.File, error) {
	// The stat above is only a prefilter. A replacement between the stat and
	// the open must not make this optional metadata lookup wait for a writer.
	// The caller verifies the opened descriptor before reading anything.
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
