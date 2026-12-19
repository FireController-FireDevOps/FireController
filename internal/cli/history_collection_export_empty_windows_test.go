package cli

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestHistoryCollectionWindowsEmptyExportTempHasProtectedOwnerACL(t *testing.T) {
	file, err := createHistoryExportFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 0 {
		t.Fatal("fresh export file is not empty")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	security, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || security == nil {
		t.Fatalf("read ACL from still-open empty export: %v", err)
	}
	control, _, err := security.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("empty export ACL does not block inheritance: %v", err)
	}
	actualOwner, _, err := security.Owner()
	if err != nil || actualOwner == nil || !actualOwner.Equals(user.User.Sid) {
		t.Fatalf("empty export owner is not the current user: %v", err)
	}
	acl, _, err := security.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		t.Fatalf("empty export ACL must contain one owner entry: %v", err)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil {
		t.Fatal(err)
	}
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERITED_ACE != 0 || !(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(user.User.Sid) {
		t.Fatal("empty export ACL allows inherited access or access by another identity")
	}
}
