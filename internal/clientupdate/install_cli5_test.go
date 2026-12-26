//go:build linux || darwin

package clientupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneKeepsReleaseNamedOnlyThroughLauncherAlias(t *testing.T) {
	home := t.TempDir()
	i := Installation{Home: home, Root: filepath.Join(home, ".local", "lib", "firecontroller")}
	bin := filepath.Join(home, ".local", "bin")
	aliases := t.TempDir()
	for n := range keepReleases + 2 {
		dir := filepath.Join(i.Root, fmt.Sprintf("%040d", n))
		if err := writeFile(filepath.Join(dir, "bin", "fc"), []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(int64(n+1), 0)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	}
	pinned := fmt.Sprintf("%040d", 0)
	alias := filepath.Join(aliases, "old-client")
	if err := os.Symlink(filepath.Join(i.Root, pinned, "bin", "fc"), alias); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// The first link contains no installation path or revision string.
	if err := os.Symlink(alias, filepath.Join(bin, "fc-pinned")); err != nil {
		t.Fatal(err)
	}
	if err := i.selectRelease(fmt.Sprintf("%040d", keepReleases+1)); err != nil {
		t.Fatal(err)
	}
	if removed, err := i.prune(); err != nil || removed != 1 {
		t.Fatal("unexpected prune result", removed, err)
	}
	if got, err := os.ReadFile(filepath.Join(bin, "fc-pinned")); err != nil || string(got) != "fixture" {
		t.Fatal("pruned an alias-pinned release", err)
	}
	if _, err := os.Stat(filepath.Join(i.Root, fmt.Sprintf("%040d", 1))); !os.IsNotExist(err) {
		t.Fatal("unpinned old release was retained", err)
	}
}

// Cancels on a later compressed input read once extraction has actually
// written part of the first entry. Small input chunks and incompressible
// fixture data make the boundary deterministic, not a timer or a race.
type cancelDuringEntryReader struct {
	in        io.Reader
	output    string
	cancel    context.CancelFunc
	cancelled bool
}

func (r *cancelDuringEntryReader) Read(p []byte) (int, error) {
	if info, err := os.Stat(r.output); err == nil && info.Size() > 0 {
		r.cancelled = true
		r.cancel()
	}
	return r.in.Read(p[:min(len(p), 4096)])
}

func TestExtractStopsInsideLargeEntryOnCancellation(t *testing.T) {
	const size = 1 << 20
	payload := make([]byte, size)
	prng := rand.NewChaCha8([32]byte{})
	_, _ = prng.Read(payload)
	var archive bytes.Buffer
	zipped := gzip.NewWriter(&archive)
	writer := tar.NewWriter(zipped)
	if err := writer.WriteHeader(&tar.Header{Name: "large", Typeflag: tar.TypeReg, Size: size, Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input := &cancelDuringEntryReader{in: bytes.NewReader(archive.Bytes()), output: filepath.Join(dir, "large"), cancel: cancel}
	if err := extract(ctx, input, dir); !errors.Is(err, context.Canceled) || !input.cancelled {
		t.Fatal("extraction did not stop in the entry", err, input.cancelled)
	}
	info, err := os.Stat(input.output)
	if err != nil || info.Size() <= 0 || info.Size() >= size {
		t.Fatal("cancellation did not leave only a partial private entry", info, err)
	}
}

func TestSameRevisionInstallRepairsLostOwnerExecuteBit(t *testing.T) {
	root := t.TempDir()
	f := &fixture{t: t, Installation: Installation{Root: filepath.Join(root, "clients"), Home: filepath.Join(root, "home")}}
	bundle := f.local(newRelease(revisionA))
	if result, err := f.Install(t.Context(), bundle, true); err != nil || result.State != "updated" {
		t.Fatal(result, err)
	}
	path := filepath.Join(f.Root, revisionA, "bin", "fc")
	for _, mode := range []os.FileMode{0o644, 0o655} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if err := verifyRelease(filepath.Join(f.Root, revisionA), revisionA); err == nil {
			t.Fatal("committed release verified without owner execute", mode)
		}
		if result, err := f.Install(t.Context(), bundle, false); err != nil || result.State != "updated" {
			t.Fatal("same-revision install did not repair mode", result, err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o100 == 0 {
			t.Fatal("program is not owner-executable after repair", info, err)
		}
	}
}
