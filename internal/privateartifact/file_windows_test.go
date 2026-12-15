package privateartifact

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestOpenedOwnerACLRequiresExplicitProtectedOwnerEntries(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	// These descriptors are inert values, never installed on any file.
	for _, tc := range []struct {
		name, descriptor string
		want             bool
	}{
		{"protected owner", "O:" + sid + "D:P(A;;FR;;;" + sid + ")", true},
		{"unprotected owner", "O:" + sid + "D:(A;;FR;;;" + sid + ")", false},
		{"protected empty ACL", "O:" + sid + "D:P", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(tc.descriptor)
			if err != nil {
				t.Fatal(err)
			}
			if got := protectedOwnerACL(sd, user.User.Sid); got != tc.want {
				t.Fatalf("descriptor accepted=%t, want %t", got, tc.want)
			}
		})
	}
}

func TestCreateLongRelativeOwnerPrivatePath(t *testing.T) {
	t.Chdir(t.TempDir())
	dir := filepath.Join(strings.Repeat("a", 90), strings.Repeat("b", 90), strings.Repeat("c", 90))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := Create(dir, "ordinary-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if filepath.Dir(file.Name()) != dir || filepath.IsAbs(file.Name()) {
		t.Fatalf("caller name changed: %q", file.Name())
	}
	if !CheckOpenedOwnerACL(file) {
		t.Fatal("new empty file did not retain its owner-only ACL")
	}
}
