package cli_test

import (
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/FireController-FireDevOps/FireController/internal/historycollect"
	"golang.org/x/sys/windows"
)

func TestHistoryCollectionCLIWindowsExportDoesNotInheritReadAccess(t *testing.T) {
	h := historyCLISetup(t, &historyCLIProvider{}, true)
	code, out, stderr := h.invoke(t, "collect", "--pulls", "47", "--key", "export-windows")
	operation := h.awaitStopped(t, historyCLIJSON[historycollect.Operation](t, code, out, stderr))
	if operation.State != "completed" {
		t.Fatalf("collection did not complete: %s", operation.State)
	}
	code, out, stderr = h.invoke(t, "pages", operation.ID)
	pages := historyCLIJSON[historycollect.PageList](t, code, out, stderr)
	if len(pages.Items) == 0 {
		t.Fatal("completed collection retained no pages")
	}

	dir := t.TempDir()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	owner := user.User.Sid
	// A normally created child would allow any authenticated user to read it.
	directorySecurity, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + owner.String() + ")(A;OICI;FR;;;AU)")
	if err != nil {
		t.Fatal(err)
	}
	directoryACL, _, err := directorySecurity.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, directoryACL, nil); err != nil {
		t.Fatal(err)
	}

	output := filepath.Join(dir, "capture.json")
	code, out, stderr = h.invoke(t, "export-page", operation.ID, pages.Items[0].ID, "--output", output)
	historyCLIJSON[struct{ Path string }](t, code, out, stderr)
	security, err := windows.GetNamedSecurityInfo(output, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil || security == nil {
		t.Fatalf("read export security descriptor: %v", err)
	}
	control, _, err := security.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("export ACL does not block inheritance: %v", err)
	}
	actualOwner, _, err := security.Owner()
	if err != nil || actualOwner == nil || !actualOwner.Equals(owner) {
		t.Fatalf("export owner is not the current user: %v", err)
	}
	acl, _, err := security.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		t.Fatalf("export ACL must contain one owner entry: %v", err)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil {
		t.Fatal(err)
	}
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERITED_ACE != 0 || !(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(owner) {
		t.Fatal("export ACL allows inherited access or access by another identity")
	}
}
