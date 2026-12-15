//go:build !windows

package privateartifact

import "os"

// Create the still-empty artifact with its final access boundary before text
// is written. Callers publish only via a no-replace same-directory link.
func Create(dir, prefix string) (*os.File, error) {
	file, err := os.CreateTemp(dir, prefix+"*")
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

// CheckOpenedOwnerACL adds no ACL check on platforms where callers enforce the
// existing owner-private permission bits directly on the open file.
func CheckOpenedOwnerACL(_ *os.File) bool { return true }
