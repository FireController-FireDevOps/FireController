package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type reportedPublicationMode struct {
	os.FileInfo
	mode os.FileMode
}

func (m reportedPublicationMode) Mode() os.FileMode { return m.mode }

func TestPreparedPublicationRejectsPermissiveReportedMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows checks the DACL on the opened handle instead of file mode bits")
	}
	if preparedPublicationPrivate(reportedPublicationMode{mode: 0640}) {
		t.Fatal("file reporting group-readable permission was accepted")
	}
	if !preparedPublicationPrivate(reportedPublicationMode{mode: 0600}) {
		t.Fatal("file reporting owner-only permission was rejected")
	}
}

func TestPreparedPublicationConfirmsOriginalOpenedIdentity(t *testing.T) {
	dir := t.TempDir()
	f, err := createPrivatePublicationFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	original, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	selected := filepath.Join(dir, "selected.json")
	if err := os.Link(f.Name(), selected); err != nil {
		t.Fatal(err)
	}
	candidate, err := os.Lstat(selected)
	if err != nil || !preparedPublicationMatches(original, candidate) {
		t.Fatalf("ordinary hard link does not match original: %v", err)
	}
	unrelated, err := createPrivatePublicationFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unrelated.Close()
	other, err := unrelated.Stat()
	if err != nil || preparedPublicationMatches(original, other) {
		t.Fatalf("different file with identical empty contents matched original: %v", err)
	}
}
