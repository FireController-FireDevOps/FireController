package reviewworkspace

import (
	"errors"
	"os"
	"path/filepath"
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

func TestFetchRetriesAfterCacheInitializationStops(t *testing.T) {
	f := realFetch(t, false, false)
	if err := os.RemoveAll(f.cache); err != nil {
		t.Fatal(err)
	}
	git := f.manager.git
	// Like a kill or a full disk: part of the repository exists, then Git fails.
	stopped := filepath.Join(t.TempDir(), "stopped-git")
	script := "#!/bin/sh\nfor last; do :; done\nmkdir -p \"$last/objects\" && exit 128\n"
	if err := os.WriteFile(stopped, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f.manager.git = stopped
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", f.candidate, f.base, ""); err == nil {
		t.Fatal("stopped initialization was accepted")
	}
	f.manager.git = git
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", f.candidate, f.base, ""); err != nil {
		t.Fatal("a stopped initialization blocked the next fetch", err)
	}
	if left, err := filepath.Glob(filepath.Join(f.manager.root, ".cache-init-*")); err != nil || len(left) != 0 {
		t.Fatal("initialization left its staging directory", left, err)
	}
}
