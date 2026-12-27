//go:build !windows

package clientupdate

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneResolvesSymlinkedLauncherScanRoots(t *testing.T) {
	home := t.TempDir()
	relocated := t.TempDir()
	i := Installation{Home: home, Root: filepath.Join(relocated, "clients")}
	bin, config := filepath.Join(relocated, "bin"), filepath.Join(relocated, "config")
	conventional := filepath.Join(home, ".local", "lib", "firecontroller")
	for link, target := range map[string]string{
		filepath.Join(home, ".local", "bin"):             bin,
		filepath.Join(home, ".config", "firecontroller"): config,
		conventional: i.Root,
	} {
		if err := os.MkdirAll(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for n := range keepReleases + 3 {
		dir := filepath.Join(i.Root, fmt.Sprintf("%040d", n))
		if err := writeFile(filepath.Join(dir, "bin", "fc"), []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(int64(n+1), 0)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	}
	first, second := fmt.Sprintf("%040d", 0), fmt.Sprintf("%040d", 1)
	firstTarget := filepath.Join(i.Root, first, "bin", "fc")
	relative, err := filepath.Rel(bin, firstTarget)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(relative, filepath.Join(bin, "pinned")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(config, "launcher"), []byte("exec "+filepath.Join(conventional, second, "bin", "fc")+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A symlinked directory *inside* a declared scan root is not followed.
	outside := t.TempDir()
	third := fmt.Sprintf("%040d", 2)
	if err := writeFile(filepath.Join(outside, "unrelated"), []byte("exec "+filepath.Join(i.Root, third, "bin", "fc")+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(config, "directory-link")); err != nil {
		t.Fatal(err)
	}
	if err := i.selectRelease(fmt.Sprintf("%040d", keepReleases+2)); err != nil {
		t.Fatal(err)
	}
	if removed, err := i.prune(t.Context()); err != nil || removed != 1 {
		t.Fatal("unexpected prune result", removed, err)
	}
	for _, revision := range []string{first, second} {
		if _, err := os.Stat(filepath.Join(i.Root, revision, "bin", "fc")); err != nil {
			t.Fatal("pruned a pinned launch target", revision, err)
		}
	}
	if _, err := os.Stat(filepath.Join(i.Root, third)); !os.IsNotExist(err) {
		t.Fatal("followed unrelated nested symlink", err)
	}
}
