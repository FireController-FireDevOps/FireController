//go:build linux || darwin

package clientupdate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A writer can replace the source path after the first open but before its
// reader sees EOF. The second archive has the same revision and valid internal
// hashes, so only the external digest distinguishes it from the requested one.
func TestLocalBundleAuthenticatesBytesActuallyStaged(t *testing.T) {
	f := setup(t)
	trusted := newRelease(revisionB)
	trustedArchive := trusted.archive(t)
	replacement := newRelease(revisionB)
	replacement.programs["fc"] += "# different but internally valid bytes\n"
	dir := t.TempDir()
	path, other := filepath.Join(dir, "source"), filepath.Join(dir, "replacement")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, replacement.archive(t), 0o600); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
			if errors.Is(err, syscall.ENXIO) && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
				continue
			}
			if err != nil {
				written <- err
				return
			}
			file := os.NewFile(uintptr(fd), path)
			// Swap the pathname while the original opened FIFO is still
			// being read; only then close it and let that reader see EOF.
			_, err = file.Write(trustedArchive)
			if err == nil {
				err = os.Rename(other, path)
			}
			written <- errors.Join(err, file.Close())
			return
		}
	}()
	result, err := f.Install(t.Context(), LocalBundle{Archive: path, SHA256: digest(trustedArchive), SourceRevision: revisionB}, false)
	if writeErr := <-written; writeErr != nil {
		t.Fatal(writeErr)
	}
	if err != nil || result.State != "updated" {
		t.Fatal(result, err)
	}
	selected, err := os.ReadFile(filepath.Join(f.Root, revisionB, "bin", "fc"))
	if err != nil || !bytes.Equal(selected, []byte(trusted.programs["fc"])) {
		t.Fatal("the staged archive was not the authenticated source", err)
	}
	f.unchanged(revisionB)
}
