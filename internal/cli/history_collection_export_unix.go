//go:build !windows

package cli

import "os"

func createHistoryExportFile(dir string) (*os.File, error) {
	file, err := os.CreateTemp(dir, ".fc-history-*")
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return nil, err
	}
	// Verify what the filesystem reports on the open, still-empty file;
	// some filesystems report chmod success without changing permissions.
	info, err := file.Stat()
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		_ = file.Close()
		_ = os.Remove(file.Name())
		if err == nil {
			err = os.ErrPermission
		}
		return nil, err
	}
	return file, nil
}
