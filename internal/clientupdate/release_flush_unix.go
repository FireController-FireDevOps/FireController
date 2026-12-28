//go:build unix

package clientupdate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func syncStagedFile(root *os.Root, path string) error {
	if !fs.ValidPath(path) || path == "." {
		return errors.New("invalid staged flush path")
	}
	// Root.OpenFile confines symlink resolution to the root, but may still
	// follow a final in-root symlink even with O_NOFOLLOW. Resolve only the
	// parent within Root and open the final name relative to that descriptor.
	parent, err := root.OpenFile(filepath.Dir(path), os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer parent.Close()
	var fd int
	for {
		fd, err = unix.Openat(int(parent.Fd()), filepath.Base(path), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err != unix.EINTR {
			break
		}
	}
	if err != nil {
		return &os.PathError{Op: "openat", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err == nil {
		if info.Mode().IsRegular() {
			err = file.Sync()
		} else {
			err = errors.New("staged flush source is not a regular file")
		}
	}
	return errors.Join(err, file.Close())
}
