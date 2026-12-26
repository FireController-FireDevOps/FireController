//go:build unix

package clientupdate

import (
	"errors"
	"os"
	"syscall"
)

func syncStagedFile(root *os.Root, path string) error {
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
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
