package reviewworkspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBorrowerPublicationGateBookkeeping(t *testing.T) {
	m := &Manager{fetchGate: make(chan struct{}, 1)}
	release, err := m.reserveBorrowerPublication(context.Background())
	if err != nil || len(m.fetchGate) != 1 || m.fetchers != 1 {
		t.Fatalf("borrower publication not reserved: %v", err)
	}
	release()
	release()
	if len(m.fetchGate) != 0 || m.fetchers != 0 {
		t.Fatal("borrower publication reservation was not released exactly once")
	}

	m.fetchGate <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = m.reserveBorrowerPublication(ctx); !errors.Is(err, errMaterialize) {
		t.Fatalf("canceled borrower publication: %v", err)
	}
	if len(m.fetchGate) != 1 || m.fetchers != 0 {
		t.Fatal("canceled borrower publication changed an occupied gate")
	}
	<-m.fetchGate
}

func TestCacheMaintenanceDueUsesLiteralPackDirectory(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache[1]")
	if due, err := cacheMaintenanceDue(cache, time.Now()); due || err != nil {
		t.Fatalf("absent packs: %v %v", due, err)
	}
	packs := filepath.Join(cache, "objects", "pack")
	if err := os.MkdirAll(packs, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= cacheMaintenancePacks; i++ {
		if err := os.WriteFile(filepath.Join(packs, fmt.Sprintf("test-%d.pack", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if due, err := cacheMaintenanceDue(cache, time.Now()); !due || err != nil {
		t.Fatalf("literal pack directory: %v %v", due, err)
	}
}

func fixturePackPaths(t *testing.T, cache, suffix string) []string {
	t.Helper()
	directory := filepath.Join(cache, "objects", "pack")
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), suffix) {
			paths = append(paths, filepath.Join(directory, entry.Name()))
		}
	}
	return paths
}

func TestFixturePackPathsUsesLiteralDirectory(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache[1]")
	directory := filepath.Join(cache, "objects", "pack")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fixture.pack", "fixture.idx"} {
		if err := os.WriteFile(filepath.Join(directory, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{".pack", ".idx"} {
		paths := fixturePackPaths(t, cache, suffix)
		if len(paths) != 1 || paths[0] != filepath.Join(directory, "fixture"+suffix) {
			t.Fatalf("unexpected fixture pack paths: %v", paths)
		}
	}
}

func TestMaintainCachesRepacksOnlyIdleCachesAndKeepsPinnedHistory(t *testing.T) {
	f := realFetch(t, false, false)
	path := filepath.Join(f.source, "source.txt")
	tip := f.candidate
	// fetch.unpackLimit=1 in the fixture: every fetch of a new tip adds a pack.
	for i := 0; i <= cacheMaintenancePacks; i++ {
		if err := os.WriteFile(path, []byte(fmt.Sprintf("tip %d\n", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		fetchFixtureGit(t, f.source, "commit", "--quiet", "-am", fmt.Sprintf("tip %d", i))
		tip = fetchFixtureGit(t, f.source, "rev-parse", "HEAD")
		if err := f.manager.Fetch(context.Background(), 77, "owner/repo", tip, f.base, ""); err != nil {
			t.Fatal(err)
		}
	}
	packs := func() int {
		return len(fixturePackPaths(t, f.cache, ".pack"))
	}
	if packs() <= cacheMaintenancePacks {
		t.Fatal("fixture did not accumulate packs", packs())
	}
	now := time.Now()
	// Pins just moved: not idle yet.
	if n, err := f.manager.MaintainCaches(t.Context(), now); !errors.Is(err, errCachesBusy) || n != 0 {
		t.Fatal("repacked a cache whose pins just moved", n, err)
	}
	later := now.Add(2 * cacheIdle)
	// A running fetch holds the gate.
	f.manager.fetchGate <- struct{}{}
	if n, err := f.manager.MaintainCaches(t.Context(), later); !errors.Is(err, errCachesBusy) || n != 0 {
		t.Fatal("repacked during a fetch", n, err)
	}
	<-f.manager.fetchGate
	if n, err := f.manager.MaintainCaches(t.Context(), later); err != nil || n != 1 {
		t.Fatal("idle cache not repacked", n, err)
	}
	if got := packs(); got > 2 {
		t.Fatal("repack left too many packs", got)
	}
	for _, sha := range []string{tip, f.base} {
		fetchFixtureGit(t, f.source, "--git-dir="+f.cache, "cat-file", "-e", sha+"^{tree}")
	}
	// The pinned tips still satisfy a fetch without the network.
	if err := f.manager.Fetch(context.Background(), 77, "owner/repo", tip, f.base, ""); err != nil {
		t.Fatal(err)
	}
}

func TestMaintainCachesKeepsWhatALiveWorkspaceBorrows(t *testing.T) {
	f := realFetch(t, false, false)
	git := func(args ...string) string {
		return fetchFixtureGit(t, f.source, append([]string{"--git-dir=" + f.cache}, args...)...)
	}
	if err := f.manager.Fetch(context.Background(), 77, "owner/repo", f.candidate, f.base, ""); err != nil {
		t.Fatal(err)
	}
	tree := git("rev-parse", f.candidate+"^{tree}")
	addPacks := func(name string) (last string) {
		for i := 0; i <= cacheMaintenancePacks; i++ {
			last = git("-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit-tree", tree, "-m", fmt.Sprintf("%s %d", name, i))
			git("update-ref", "refs/heads/pin", last)
			git("repack", "-d", "-q")
		}
		git("update-ref", "-d", "refs/heads/pin")
		return last
	}
	// The workspace's own commit has lost its pin, long enough ago to expire.
	borrowed := addPacks("borrowed")
	old := time.Now().Add(-72 * time.Hour)
	packs := fixturePackPaths(t, f.cache, "")
	for _, pack := range packs {
		if err := os.Chtimes(pack, old, old); err != nil {
			t.Fatal(err)
		}
	}
	workspace := filepath.Join(f.manager.root, "workspaces", "review_attempt_"+fmt.Sprintf("%032x", 1))
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * cacheIdle)
	if n, err := f.manager.MaintainCaches(t.Context(), later); err != nil || n != 1 {
		t.Fatal("a live workspace stopped the repack", n, err)
	}
	if packs = fixturePackPaths(t, f.cache, ".pack"); len(packs) != 1 {
		t.Fatal("repack left too many packs", len(packs))
	}
	git("cat-file", "-e", borrowed+"^{tree}")
}

func TestForegroundFetchInterruptsCacheRepack(t *testing.T) {
	f := realFetch(t, true, true)
	marker := filepath.Join(t.TempDir(), "repacking")
	wrapper := filepath.Join(t.TempDir(), "git")
	// Hold only the background repack. The warm fetch should not have to
	// wait for the maintenance deadline or try the network.
	script := fmt.Sprintf(`import os,sys,time
if 'repack' in sys.argv:
 open(%q,'w').close()
 time.sleep(20)
os.execv(%q,sys.argv)
`, marker, f.manager.git)
	writePythonFixtureLauncher(t, wrapper, f.python, script)
	f.manager.git = wrapper
	for i := 0; i <= cacheMaintenancePacks; i++ {
		if err := os.WriteFile(filepath.Join(f.cache, "objects", "pack", fmt.Sprintf("test-%d.pack", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := f.manager.MaintainCaches(ctx, time.Now()); done <- err }()
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatal("maintenance stopped before repacking", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	err := f.manager.Fetch(WithFetchBudget(ctx, 3*time.Second), 77, "owner/repo", f.candidate, f.base, "")
	cancel()
	if result := <-done; err != nil || !errors.Is(result, errCachesBusy) {
		t.Fatal("fetch did not take precedence", err, result)
	}
}

func TestRestackScratchBorrowsCacheObjects(t *testing.T) {
	f := realFetch(t, true, true)
	if _, err := os.MkdirTemp(f.manager.root, ".restack-"); err != nil {
		t.Fatal(err)
	}
	if present, err := f.manager.workspacesPresent(); err != nil || !present {
		t.Fatal("restack borrower missed", err)
	}
}
