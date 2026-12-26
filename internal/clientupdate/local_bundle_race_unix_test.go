//go:build linux || darwin

package clientupdate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
)

// Use ordinary regular files and replace the path deterministically after
// opening it. Both bundles have valid internal hashes and the same revision;
// only the external digest distinguishes the requested archive.
func TestLocalBundleAuthenticatesBytesActuallyStaged(t *testing.T) {
	f := setup(t)
	trusted := newRelease(revisionB)
	trustedArchive := trusted.archive(t)
	replacement := newRelease(revisionB)
	replacement.programs["fc"] += "# different but internally valid bytes\n"
	dir := t.TempDir()
	path, other, staged := filepath.Join(dir, "source"), filepath.Join(dir, "replacement"), filepath.Join(dir, "staged")
	if err := os.WriteFile(path, trustedArchive, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, replacement.archive(t), 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := openLocalArchive(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	if err := stageOpenedLocalArchive(t.Context(), source, staged, digest(trustedArchive)); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(staged); err != nil || !bytes.Equal(data, trustedArchive) {
		t.Fatal("staged bytes did not match the opened source", err)
	}
	// The full Install path must refuse the new valid-but-unrequested bytes.
	bundle := LocalBundle{Archive: path, SHA256: digest(trustedArchive), SourceRevision: revisionB}
	if _, err := f.Install(t.Context(), bundle, false); err == nil {
		t.Fatal("accepted the replacement with the trusted archive's digest")
	}
	f.unchanged(revisionA)
	bundle.Archive = staged
	if result, err := f.Install(t.Context(), bundle, false); err != nil || result.State != "updated" {
		t.Fatal(result, err)
	}
	selected, err := os.ReadFile(filepath.Join(f.Root, revisionB, "bin", "fc"))
	if err != nil || !bytes.Equal(selected, []byte(trusted.programs["fc"])) {
		t.Fatal("the staged archive was not the authenticated source", err)
	}
	f.unchanged(revisionB)
}

func TestLocalBundleRejectsFIFOWithoutWaitingForWriter(t *testing.T) {
	dir := t.TempDir()
	path, staged := filepath.Join(dir, "fifo"), filepath.Join(dir, "staged")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- stageLocalArchive(t.Context(), path, staged, digest([]byte("unused"))) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted nonregular source")
		}
	case <-time.After(time.Second):
		t.Fatal("waited on a FIFO with no writer")
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("nonregular source left staged output", err)
	}
}

func TestLocalBundleRejectsOversizedAndCancelledCopy(t *testing.T) {
	dir := t.TempDir()
	path, staged := filepath.Join(dir, "oversize"), filepath.Join(dir, "staged")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(clientbundlemodel.MaxArchiveBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stageLocalArchive(t.Context(), path, staged, digest([]byte("unused"))); err == nil {
		t.Fatal("accepted oversized regular source")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := stageLocalArchive(ctx, path, staged, digest([]byte("unused"))); !errors.Is(err, context.Canceled) {
		t.Fatal("copy ignored cancellation", err)
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed copy left staged output", err)
	}
}

func TestLocalArchiveReaderStopsBeforeMoreInputAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := bytes.NewReader([]byte("abcd"))
	r := localArchiveReader{ctx: ctx, reader: source}
	data := make([]byte, 2)
	if n, err := r.Read(data); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	cancel()
	if n, err := r.Read(data); n != 0 || !errors.Is(err, context.Canceled) || source.Len() != 2 {
		t.Fatal("read past cancellation", n, err, source.Len())
	}
}
