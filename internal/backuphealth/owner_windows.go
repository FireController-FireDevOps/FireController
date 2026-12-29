package backuphealth

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

func keepOwner(*os.File, os.FileInfo) error { return nil }

// mirrorOutput has already checked for an absolute, clean path. Match
// Go's extended paths when CreateFileW is subject to MAX_PATH.
func directoryPath(dir string) string {
	if len(dir) < 248 || strings.HasPrefix(dir, `\\?\`) || strings.HasPrefix(dir, `\\.\`) {
		return dir
	}
	if tail, ok := strings.CutPrefix(dir, `\\`); ok {
		return `\\?\UNC\` + tail
	}
	return `\\?\` + dir
}

func canPublishIn(dir string) bool {
	path, err := windows.UTF16PtrFromString(directoryPath(dir))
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
