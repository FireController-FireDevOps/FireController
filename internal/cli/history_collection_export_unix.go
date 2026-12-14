//go:build !windows

package cli

import "os"

func createHistoryExportFile(dir string) (*os.File, error) {
	return createProtectedArtifactFile(dir, ".fc-history-")
}

func createPrivatePublicationFile(dir string) (*os.File, error) {
	return createProtectedArtifactFile(dir, ".fc-publication-")
}

// Create the still-empty artifact with its final access boundary before text
// is written. Callers publish only via a no-replace same-directory link.
func createProtectedArtifactFile(dir, prefix string) (*os.File, error) {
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
