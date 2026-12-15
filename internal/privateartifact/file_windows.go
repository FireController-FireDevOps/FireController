package privateartifact

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Create the still-empty artifact with its final access boundary before text
// is written. Callers publish only via a no-replace same-directory link.
func Create(dir, prefix string) (*os.File, error) {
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
	if !filepath.IsAbs(path) {
		path, err = filepath.Abs(path)
		if err != nil {
			return nil, err
		}
	}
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
		err = ErrACLUnsupported
	}
	if err != nil {
		_ = windows.CloseHandle(handle)
		_ = os.Remove(name)
		return nil, err
	}
	return os.NewFile(uintptr(handle), name), nil
}

// CheckOpenedOwnerACL verifies the already opened file and does not resolve its
// pathname a second time. A protected DACL with only explicit, ordinary
// current-owner allow entries is the supported portable fragment of Windows
// file ACLs. Unknown ACE types, implicit access and unsupported volumes fail
// closed. Privileged access outside Windows discretionary ACLs is not asserted.
func CheckOpenedOwnerACL(file *os.File) bool {
	handle := windows.Handle(file.Fd())
	defer runtime.KeepAlive(file)
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(handle, nil, 0, nil, nil, &flags, nil, 0); err != nil || flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	return err == nil && sd != nil && protectedOwnerACL(sd, user.User.Sid)
}

func protectedOwnerACL(sd *windows.SECURITY_DESCRIPTOR, expectedOwner *windows.SID) bool {
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(expectedOwner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil || acl.AceCount == 0 {
		return false
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil || ace == nil {
			return false
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 ||
			int(ace.Header.AceSize) != int(unsafe.Offsetof(ace.SidStart))+owner.Len() ||
			!(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(owner) {
			return false
		}
	}
	return true
}
