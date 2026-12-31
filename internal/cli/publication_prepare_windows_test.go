package cli

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsPreparedPublicationKeepsProtectedOwnerACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic-publication.json")
	payload := []byte(`{"description":"inert fixture"}`)
	if err := savePreparedPublication(t.Context(), path, payload); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(payload) {
		t.Fatal("saved publication payload changed")
	}
	security, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || security == nil {
		t.Fatalf("read final security descriptor: %v", err)
	}
	control, _, err := security.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("final artifact ACL does not block inheritance: %v", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	actualOwner, _, err := security.Owner()
	if err != nil || actualOwner == nil || !actualOwner.Equals(user.User.Sid) {
		t.Fatalf("final artifact owner is not the current user: %v", err)
	}
	acl, _, err := security.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		t.Fatalf("final artifact ACL must contain one owner entry: %v", err)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil {
		t.Fatal(err)
	}
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERITED_ACE != 0 || !(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(user.User.Sid) {
		t.Fatal("final artifact ACL is not owner-only")
	}
}
