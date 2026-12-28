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
	"math"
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
	if removed, err := i.prune(t.Context()); err != nil || removed != 1 {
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

// Header-only directory entries still expose the PAX size to archive/tar's
// caller, but have no body to write. Exercise the extractor's own budget
// without allocating or writing a release-sized payload.
func TestExtractRejectsNegativeAndOverflowingPAXSizes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers []*tar.Header
	}{
		{"negative", []*tar.Header{{Name: "refused", Typeflag: tar.TypeDir, Size: -1, Mode: 0o755, Format: tar.FormatPAX}}},
		{"overflow", []*tar.Header{
			{Name: "one", Typeflag: tar.TypeDir, Size: 1, Mode: 0o755, Format: tar.FormatPAX},
			{Name: "refused", Typeflag: tar.TypeDir, Size: math.MaxInt64, Mode: 0o755, Format: tar.FormatPAX},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var archive bytes.Buffer
			zipped := gzip.NewWriter(&archive)
			writer := tar.NewWriter(zipped)
			for _, header := range tc.headers {
				if err := writer.WriteHeader(header); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := zipped.Close(); err != nil {
				t.Fatal(err)
			}
			// Verify the malicious size really survives decoding.
			unzipped, err := gzip.NewReader(bytes.NewReader(archive.Bytes()))
			if err != nil {
				t.Fatal(err)
			}
			defer unzipped.Close()
			reader := tar.NewReader(unzipped)
			for _, expected := range tc.headers {
				h, err := reader.Next()
				if err != nil || h.Size != expected.Size {
					t.Fatalf("fixture did not preserve directory size: %v %v", h, err)
				}
				if (expected.Size < 0 || expected.Size == math.MaxInt64) && h.PAXRecords["size"] != fmt.Sprint(expected.Size) {
					t.Fatal("fixture did not use a PAX size record")
				}
			}
			dir := t.TempDir()
			if err := extract(t.Context(), bytes.NewReader(archive.Bytes()), dir); err == nil {
				t.Fatal("accepted invalid archive size")
			}
			if _, err := os.Stat(filepath.Join(dir, "refused")); !os.IsNotExist(err) {
				t.Fatal("created refused archive entry", err)
			}
		})
	}
}

func TestExtractEntryCountBoundary(t *testing.T) {
	for _, count := range []int{maxInstalledFiles, maxInstalledFiles + 1} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var archive bytes.Buffer
			zipped := gzip.NewWriter(&archive)
			writer := tar.NewWriter(zipped)
			for n := range count {
				// Repeated directory entries exercise the actual count limit
				// without creating 50,000 files/directories on the host.
				name := "same"
				if n == maxInstalledFiles {
					name = "refused"
				}
				if err := writer.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := zipped.Close(); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			err := extract(t.Context(), bytes.NewReader(archive.Bytes()), dir)
			if count == maxInstalledFiles && err != nil || count > maxInstalledFiles && err == nil {
				t.Fatalf("unexpected result for %d archive entries: %v", count, err)
			}
			if _, err := os.Stat(filepath.Join(dir, "refused")); !os.IsNotExist(err) {
				t.Fatal("created entry beyond the count limit", err)
			}
		})
	}
}

func TestExtractByteCountBoundary(t *testing.T) {
	for _, size := range []int64{maxInstalledBytes, maxInstalledBytes + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			var archive bytes.Buffer
			zipped := gzip.NewWriter(&archive)
			writer := tar.NewWriter(zipped)
			// A bodyless entry lets the actual production byte budget be
			// tested at 1 GiB without creating a 1 GiB file.
			if err := writer.WriteHeader(&tar.Header{Name: "boundary", Typeflag: tar.TypeDir, Size: size, Mode: 0o755, Format: tar.FormatPAX}); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := zipped.Close(); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			err := extract(t.Context(), bytes.NewReader(archive.Bytes()), dir)
			if size == maxInstalledBytes {
				if err != nil {
					t.Fatal(err)
				}
				if info, err := os.Stat(filepath.Join(dir, "boundary")); err != nil || !info.IsDir() {
					t.Fatal("exact byte boundary did not create directory", err)
				}
			} else {
				if err == nil {
					t.Fatal("accepted byte budget overflow")
				}
				if _, err := os.Stat(filepath.Join(dir, "boundary")); !os.IsNotExist(err) {
					t.Fatal("created entry beyond byte limit", err)
				}
			}
		})
	}
}

func TestLocateHelperOnlyDedicatedWakePath(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dedicated := filepath.Join(root, "wake", "fc-wake")
	bundled := filepath.Join(root, revisionA, "bin", "fc-wake")
	for _, path := range []string{dedicated, bundled} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got, managed := managedRoot(path); !managed || got != root {
			t.Fatal("ordinary managed client location changed", path, got, managed)
		}
	}
	for _, entry := range []struct {
		path    string
		managed bool
	}{
		{dedicated, true}, {bundled, false},
		{filepath.Join(root, "dedicated-alias"), true}, {filepath.Join(root, "bundled-alias"), false},
	} {
		if entry.path != dedicated && entry.path != bundled {
			target := bundled
			if entry.managed {
				target = dedicated
			}
			if err := os.Symlink(target, entry.path); err != nil {
				t.Fatal(err)
			}
		}
		installation, executable, managed, err := LocateHelper(entry.path)
		if err != nil || managed != entry.managed {
			t.Fatalf("%s: managed=%v, want %v, err=%v", entry.path, managed, entry.managed, err)
		}
		if managed && (installation.Root != root || executable != dedicated) {
			t.Fatal("helper rollback or replacement would use the wrong path", installation.Root, executable)
		}
	}
}
