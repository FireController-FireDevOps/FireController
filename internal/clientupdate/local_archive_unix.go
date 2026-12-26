//go:build unix

package clientupdate

import (
	"errors"
	"os"
	"syscall"
)

// Never open a known device or pipe, and use a nonblocking open plus an
// opened-file kind check so replacing the pathname with a FIFO cannot wait
// for a writer while holding the installation lock.
func openLocalArchive(path string) (*os.File, error) {
	if info, err := os.Stat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errors.New("the local bundle must be a regular file")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("the local bundle must be a regular file")
	}
	return file, nil
}
