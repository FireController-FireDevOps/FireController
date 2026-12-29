package backuphealth

import (
	"os"
	"strings"
	"unsafe"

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
	// CreateFile needs BACKUP_SEMANTICS to open directories. On a backup
	// account that can grant access beyond the rights of an ordinary create.
	// Use the handle only to identify the directory, then reopen that object
	// without backup intent to check FILE_ADD_FILE (FILE_WRITE_DATA).
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	root, err := windows.CreateFile(path, 0, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(root)
	var empty windows.NTUnicodeString
	attrs := windows.OBJECT_ATTRIBUTES{RootDirectory: root, ObjectName: &empty}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var h windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, windows.FILE_WRITE_DATA, &attrs, &status, nil, 0, share, windows.FILE_OPEN, windows.FILE_DIRECTORY_FILE, 0, 0)
	if err != nil {
		return false
	}
	return windows.CloseHandle(h) == nil
}
