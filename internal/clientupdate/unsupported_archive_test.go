//go:build !unix

package clientupdate

import (
	"errors"
	"testing"
)

func TestNonUnixArchiveOperationsAreUnsupported(t *testing.T) {
	if supported {
		t.Fatal("non-Unix managed updater unexpectedly supported")
	}
	if file, err := openLocalArchive("unused"); file != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("openLocalArchive: file=%v err=%v", file, err)
	}
	if err := syncStagedFile(nil, "unused"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("syncStagedFile: %v", err)
	}
}
