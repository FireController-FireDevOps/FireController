package reviewworkspace

import (
	"errors"
	"os"
	"testing"
)

func TestCheckoutRootIdentityMatchesOrdinaryDirectoryMetadata(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	identity, err := root.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyCheckoutRootIdentity(root, identity); err != nil {
		t.Fatal(err)
	}

	other, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := verifyCheckoutRootIdentity(other, identity); !errors.Is(err, errVerification) {
		t.Fatalf("unrelated directory identity: %v", err)
	}
	if err := verifyCheckoutRootIdentity(root, nil); !errors.Is(err, errVerification) {
		t.Fatalf("missing directory identity: %v", err)
	}
}
