package backuphealth

import (
	"os"

	"golang.org/x/sys/windows"
)

func keepOwner(*os.File, os.FileInfo) error { return nil }

func canPublishIn(dir string) bool {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return false
	}
	// FILE_WRITE_DATA on a directory is FILE_ADD_FILE. Ask for that
	// right without creating a probe file during report selection.
	h, err := windows.CreateFile(path, windows.FILE_WRITE_DATA,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return false
	}
	return windows.CloseHandle(h) == nil
}
