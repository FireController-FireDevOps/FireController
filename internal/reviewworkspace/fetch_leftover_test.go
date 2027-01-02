package reviewworkspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A Git killed while it writes a pin leaves that ref's lock file behind.
func TestFetchAcceptsVerifiedObjectsBehindAStalePinLock(t *testing.T) {
	f := realFetch(t, true, true)
	pins := filepath.Join(f.cache, "refs", "firecontroller", "cache")
	if err := os.MkdirAll(pins, 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(pins, "candidate.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", f.candidate, f.base, ""); err != nil {
		t.Fatal("a stale pin lock refused verified source", err)
	}
	if got := fetchFixtureGit(t, f.source, "--git-dir="+f.cache, "rev-parse", "refs/firecontroller/cache/base"); got != f.base {
		t.Fatal("the other pin was not kept", got)
	}
	if _, err := os.Lstat(lock); err != nil {
		t.Fatal("fetch removed a lock it does not own", err)
	}
}

func TestFetchClearsPartialPacksOfStoppedDownloads(t *testing.T) {
	f := realFetch(t, false, false)
	packs := filepath.Join(f.cache, "objects", "pack")
	partial, kept := filepath.Join(packs, "tmp_pack_abc123"), filepath.Join(packs, "pack-unrelated.keep")
	for _, path := range []string{partial, kept} {
		if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", f.candidate, f.base, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a stopped download kept its partial pack", err)
	}
	if _, err := os.Lstat(kept); err != nil {
		t.Fatal("fetch removed a file that is not a partial pack", err)
	}
}

func TestFetchRetriesFreshCacheAfterInitializationStops(t *testing.T) {
	f := realFetch(t, false, false)
	fresh, _ := f.manager.CachePath(78)
	git := f.manager.git
	// Failed init may leave private staging data, but a confirmed stopped
	// writer permits rollback of only its original empty placeholder.
	stopped := filepath.Join(t.TempDir(), "stopped-git")
	script := "#!/bin/sh\nfor last; do :; done\nmkdir -p \"$last/objects\" && exit 128\n"
	if err := os.WriteFile(stopped, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f.manager.git = stopped
	if err := f.manager.Fetch(t.Context(), 78, "owner/repo", f.candidate, f.base, ""); !errors.Is(err, errMaterialize) {
		t.Fatalf("stopped initialization result: %v", err)
	}
	if known, err := f.manager.readCacheWriterBaseline(78); err != nil || known {
		t.Fatalf("stopped initialization established a baseline: %v %v", known, err)
	}
	if _, err := os.Lstat(fresh); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed initialization left its empty placeholder", err)
	}
	f.manager.git = git
	if err := f.manager.Fetch(t.Context(), 78, "owner/repo", f.candidate, f.base, ""); err != nil {
		t.Fatalf("fresh initialization retry result: %v", err)
	}
	if known, err := f.manager.readCacheWriterBaseline(78); err != nil || !known {
		t.Fatalf("fresh retry did not establish a baseline: %v %v", known, err)
	}
	if left, err := fixtureCacheInitEntries(f.manager.root); err != nil || len(left) != 0 {
		t.Fatal("initialization left its staging directory despite confirmed absence", left, err)
	}
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", f.candidate, f.base, ""); err != nil {
		t.Fatal("separately qualified cache was not usable", err)
	}
}

func fixtureCacheInitEntries(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".cache-init-") {
			paths = append(paths, filepath.Join(root, entry.Name()))
		}
	}
	return paths, nil
}

func TestFixtureCacheInitEntriesUsesLiteralDirectory(t *testing.T) {
	for _, name := range []string{"cache[", "cache[1]"} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), name)
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			staging := filepath.Join(root, ".cache-init-stage")
			if err := os.Mkdir(staging, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "unrelated"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			left, err := fixtureCacheInitEntries(root)
			if err != nil || len(left) != 1 || left[0] != staging {
				t.Fatalf("unexpected staging entries: %v, %v", left, err)
			}
		})
	}
}
