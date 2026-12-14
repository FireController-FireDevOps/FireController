package cli

import (
	"crypto/rand"

	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func createHistoryExportFile(dir string) (*os.File, error) {
	return createProtectedArtifactFile(dir, ".fc-history-")
}

func createPrivatePublicationFile(dir string) (*os.File, error) {
	return createProtectedArtifactFile(dir, ".fc-publication-")
}

// Create the still-empty artifact with its final access boundary before text
// is written. Callers publish only via a no-replace same-directory link.
func createProtectedArtifactFile(dir, prefix string) (*os.File, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	owner := user.User.Sid.String()
	// Grant only the current owner access, with inheritance disabled at creation.
	descriptor, err := windows.SecurityDescriptorFromString("O:" + owner + "D:P(A;;FA;;;" + owner + ")")
	if err != nil {
		return nil, err
	}
	attributes := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: descriptor,
	}

	name := filepath.Join(dir, prefix+rand.Text())
	path := name
	// Match Go file operations on long absolute drive and UNC paths.
	if len(path) >= 248 && !strings.HasPrefix(path, `\\?\`) && !strings.HasPrefix(path, `\\.\`) {
		if strings.HasPrefix(path, `\\`) {
			path = `\\?\UNC\` + path[2:]
		} else {
			path = `\\?\` + path
		}
	}
	filename, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(filename, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, &attributes, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	var flags uint32
	err = windows.GetVolumeInformationByHandle(handle, nil, 0, nil, nil, &flags, nil, 0)
	if err == nil && flags&windows.FILE_PERSISTENT_ACLS == 0 {
		err = errHistoryExportVolumeACL
	}
	if err != nil {
		_ = windows.CloseHandle(handle)
		_ = os.Remove(name)
		return nil, err
	}
	return os.NewFile(uintptr(handle), name), nil
}
