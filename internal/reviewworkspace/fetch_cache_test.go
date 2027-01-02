package reviewworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

type realFetchFixture struct {
	manager                         *Manager
	source, cache, log, git, python string
	base, candidate                 string
}

func fetchFixtureGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("real Git unavailable")
	}
	command := exec.Command(git, append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	command.Dir = directory
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0"}
	body, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("private fixture Git failed: %v %s", err, body)
	}
	return strings.TrimSpace(string(body))
}

// Keep the executable and Python program separate so interpreter paths with
// spaces do not become ambiguous shebang arguments.
func writePythonFixtureLauncher(t *testing.T, launcher, python, script string) {
	t.Helper()
	program := launcher + ".py"
	if err := os.WriteFile(program, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	quote := func(value string) string {
		return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
	}
	command := "#!/bin/sh\nexec " + quote(python) + " " + quote(program) + " \"$@\"\n"
	if err := os.WriteFile(launcher, []byte(command), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestPythonFixtureLauncherPreservesInterpreterPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture launcher uses a POSIX shell")
	}
	dir := filepath.Join(t.TempDir(), "python tools")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	python := filepath.Join(dir, "fake python")
	if err := os.WriteFile(python, []byte("#!/bin/sh\nprintf '%s\\n' \"$2\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(t.TempDir(), "fixture launcher")
	writePythonFixtureLauncher(t, launcher, python, "unused in this test")
	out, err := exec.Command(launcher, "hello world").CombinedOutput()
	if err != nil || string(out) != "hello world\n" {
		t.Fatalf("fixture launcher: %q %v", out, err)
	}
}

func realFetch(t *testing.T, rejectNetwork bool, provisionLocal bool) realFetchFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("controlled local Git requires Unix")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python unavailable")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	fetchFixtureGit(t, dir, "init", "--quiet", "--template=", source)
	path := filepath.Join(source, "source.txt")
	if err := os.WriteFile(path, []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fetchFixtureGit(t, source, "add", "source.txt")
	fetchFixtureGit(t, source, "commit", "--quiet", "-m", "base")
	base := fetchFixtureGit(t, source, "rev-parse", "HEAD")
	if err := os.WriteFile(path, []byte("candidate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fetchFixtureGit(t, source, "commit", "--quiet", "-am", "candidate")
	candidate := fetchFixtureGit(t, source, "rev-parse", "HEAD")
	root, log := filepath.Join(dir, "owned"), filepath.Join(dir, "calls.jsonl")
	wrapper := filepath.Join(dir, "controlled-git")
	script := fmt.Sprintf(`import json,os,subprocess,sys
a=sys.argv[1:]
record={'args':a}
if 'fetch' in a:
 gitdir=next(x for x in a if x.startswith('--git-dir='))
 record['prior_refs']=subprocess.check_output([%q,gitdir,'for-each-ref','--format=%%(refname):%%(objectname)'],text=True).splitlines()
with open(%q,'a') as out:out.write(json.dumps(record)+'\n')
if 'fetch' in a:
 if %s:sys.exit(93)
 i=a.index('fetch')
 if a[i+1]=='--refetch':i+=1
 if a[i+1:i+6]!=['--no-tags','--no-recurse-submodules','--no-write-fetch-head','--','https://github.com/owner/repo.git']:sys.exit(94)
 a[i+5]=%q
 if os.getenv('TEST_LOOSE_FETCH'):
  pos=a.index('fetch')
  a[pos:pos]=['-c','fetch.unpackLimit=1000']
 a=['-c','protocol.file.allow=always']+a
os.execv(%q,[%q]+a)
`, git, log, map[bool]string{true: "True", false: "False"}[rejectNetwork], source, git, git)
	writePythonFixtureLauncher(t, wrapper, python, script)
	manager, err := New(root, wrapper)
	if err != nil {
		t.Fatal(err)
	}
	cache, _ := manager.CachePath(77)
	// Establish the same writer baseline as a fresh initialized cache.
	// This fixture deliberately does not populate the selected objects until
	// after initialization so each test still controls its initial closure.
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	manager.fetchGate <- struct{}{}
	initErr := manager.initializeCache(t.Context(), 77, cache)
	<-manager.fetchGate
	if initErr != nil {
		t.Fatal(initErr)
	}
	if provisionLocal {
		if err := os.CopyFS(filepath.Join(cache, "objects"), os.DirFS(filepath.Join(source, ".git", "objects"))); err != nil {
			t.Fatal(err)
		}
	}
	return realFetchFixture{manager: manager, source: source, cache: cache, log: log, git: git, python: python, base: base, candidate: candidate}
}

func (f realFetchFixture) fetchCalls(t *testing.T) []struct {
	Args      []string `json:"args"`
	PriorRefs []string `json:"prior_refs"`
} {
	t.Helper()
	body, err := os.ReadFile(f.log)
	if err != nil {
		t.Fatal(err)
	}
	var calls []struct {
		Args      []string `json:"args"`
		PriorRefs []string `json:"prior_refs"`
	}
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		var record struct {
			Args      []string `json:"args"`
			PriorRefs []string `json:"prior_refs"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if suffixAfter(record.Args, "fetch") != nil {
			calls = append(calls, record)
		}
	}
	return calls
}

func TestFetchCachedCompleteClosureSkipsNetworkAndPinsExactObjects(t *testing.T) {
	f := realFetch(t, true, true)
	if err := f.manager.Fetch(context.Background(), 77, "owner/repo", f.candidate, f.base, "private-fixture-token"); err != nil {
		t.Fatal(err)
	}
	if len(f.fetchCalls(t)) != 0 {
		t.Fatal("complete cache attempted network")
	}
	for ref, sha := range map[string]string{"candidate": f.candidate, "base": f.base} {
		if got := fetchFixtureGit(t, f.source, "--git-dir="+f.cache, "rev-parse", "refs/firecontroller/cache/"+ref); got != sha {
			t.Fatal("private pin differs from selected source")
		}
	}
	config, err := os.ReadFile(filepath.Join(f.cache, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(config), "private-fixture-token") || strings.Contains(string(config), "Authorization") || strings.Contains(string(config), "github.com") {
		t.Fatal("credentials or remote were persisted")
	}
}

func TestQuietClosureDetectsMissingReachableBlobAndFetchFailsClosed(t *testing.T) {
	f := realFetch(t, true, true)
	if !f.manager.completeFetchObjects(context.Background(), f.cache, "--git-dir="+f.cache, f.candidate, f.base) {
		t.Fatal("complete fixture was unavailable")
	}
	blob := fetchFixtureGit(t, f.source, "rev-parse", "HEAD:source.txt")
	if err := os.Remove(filepath.Join(f.cache, "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if got := fetchFixtureGit(t, f.source, "--git-dir="+f.cache, "rev-parse", f.candidate+"^{commit}"); got != f.candidate {
		t.Fatal("fixture lost commit rather than blob")
	}
	if f.manager.completeFetchObjects(context.Background(), f.cache, "--git-dir="+f.cache, f.candidate, f.base) {
		t.Fatal("quiet traversal missed absent blob")
	}
	if err := f.manager.Fetch(context.Background(), 77, "owner/repo", f.candidate, f.base, ""); !errors.Is(err, errMaterialize) {
		t.Fatalf("missing blob accepted: %v", err)
	}
	if len(f.fetchCalls(t)) != 1 {
		t.Fatal("incomplete cache did not attempt bounded source fetch")
	}
	if got := fetchFixtureGit(t, f.source, "--git-dir="+f.cache, "for-each-ref", "--format=%(refname)"); got != "" {
		t.Fatal("unverified objects gained cache pins")
	}
}

// Git tells the remote it has every pinned commit, so an ordinary fetch never
// brings back a file that a damaged cache lost from one.
func TestFetchRepairsAPinnedCacheThatLostAFile(t *testing.T) {
	f := realFetch(t, false, true)
	fetch := func() error {
		return f.manager.Fetch(t.Context(), 77, "owner/repo", f.candidate, f.base, "")
	}
	if err := fetch(); err != nil {
		t.Fatal(err)
	}
	blob := fetchFixtureGit(t, f.source, "rev-parse", "HEAD:source.txt")
	if err := os.Remove(filepath.Join(f.cache, "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if err := fetch(); err != nil {
		t.Fatal("a cache missing one file was not repaired", err)
	}
	if calls := f.fetchCalls(t); len(calls) != 2 || suffixAfter(calls[0].Args, "fetch")[1] == "--refetch" || suffixAfter(calls[1].Args, "fetch")[1] != "--refetch" {
		t.Fatalf("want one ordinary fetch, then one full download: %v", calls)
	}
}

// GitHub sends a changed file as a difference from the version the cache claims
// to hold, so a download can fail outright when that version is the lost file.
func TestFetchRepairsACacheThatLostTheFileADownloadBuildsOn(t *testing.T) {
	f := realFetch(t, false, false)
	path := filepath.Join(f.source, "source.txt")
	var text strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&text, "line %d %x\n", i, i*i*7919)
	}
	commit := func(content string) string {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		fetchFixtureGit(t, f.source, "commit", "--quiet", "-am", "large file")
		return fetchFixtureGit(t, f.source, "rev-parse", "HEAD")
	}
	first := commit(text.String())
	// Reproduce an older cache with loose objects so one file can be
	// removed without also damaging its commit.
	f.manager.env = append(f.manager.env, "TEST_LOOSE_FETCH=1")
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", first, f.base, ""); err != nil {
		t.Fatal(err)
	}
	blob := fetchFixtureGit(t, f.source, "rev-parse", first+":source.txt")
	if err := os.Remove(filepath.Join(f.cache, "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	next := commit(text.String() + "one more line\n")
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", next, f.base, ""); err != nil {
		t.Fatal("a failed download on a damaged cache was not repaired", err)
	}
	calls := f.fetchCalls(t)
	if len(calls) != 3 || suffixAfter(calls[1].Args, "fetch")[1] == "--refetch" || suffixAfter(calls[2].Args, "fetch")[1] != "--refetch" {
		t.Fatalf("want one ordinary fetch, then one full download: %v", calls)
	}
}

func TestFetchDoesNotRepeatAFailedDownloadOnAnIntactCache(t *testing.T) {
	f := realFetch(t, true, false)
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", f.candidate, f.base, ""); !errors.Is(err, errMaterialize) {
		t.Fatal("failed download accepted", err)
	}
	if calls := f.fetchCalls(t); len(calls) != 1 {
		t.Fatalf("a failed download was repeated: %v", calls)
	}
}

func TestQuietClosureRejectsMissingBlobOnlyOnDivergentBase(t *testing.T) {
	f := realFetch(t, true, false)
	ctx := t.Context()
	gitDir := "--git-dir=" + f.cache
	fetchFixtureGit(t, f.source, "checkout", "--quiet", "--detach", f.base)
	if err := os.WriteFile(filepath.Join(f.source, "base-only.txt"), []byte("base-side fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fetchFixtureGit(t, f.source, "add", "base-only.txt")
	fetchFixtureGit(t, f.source, "commit", "--quiet", "-m", "divergent base fixture")
	divergentBase := fetchFixtureGit(t, f.source, "rev-parse", "HEAD")
	if common := fetchFixtureGit(t, f.source, "merge-base", f.candidate, divergentBase); common != f.base {
		t.Fatal("fixture did not create two divergent tips")
	}
	if err := os.CopyFS(filepath.Join(f.cache, "objects"), os.DirFS(filepath.Join(f.source, ".git", "objects"))); err != nil {
		t.Fatal(err)
	}
	if !f.manager.completeFetchObjects(ctx, f.cache, gitDir, f.candidate, divergentBase) {
		t.Fatal("both complete fixture branches should be accepted")
	}
	blob := fetchFixtureGit(t, f.source, "rev-parse", divergentBase+":base-only.txt")
	if err := os.Remove(filepath.Join(f.cache, "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if got := fetchFixtureGit(t, f.source, gitDir, "rev-parse", divergentBase+"^{commit}"); got != divergentBase {
		t.Fatal("fixture lost the base commit rather than its reachable blob")
	}
	if !f.manager.completeFetchObjects(ctx, f.cache, gitDir, f.candidate, f.candidate) {
		t.Fatal("candidate closure should remain complete")
	}
	if f.manager.completeFetchObjects(ctx, f.cache, gitDir, f.candidate, divergentBase) {
		t.Fatal("paired traversal missed the base-only blob")
	}
	if err := f.manager.Fetch(ctx, 77, "owner/repo", f.candidate, divergentBase, ""); !errors.Is(err, errMaterialize) {
		t.Fatalf("incomplete base was accepted: %v", err)
	}
	if got := fetchFixtureGit(t, f.source, gitDir, "for-each-ref", "--format=%(refname)"); got != "" {
		t.Fatal("incomplete base gained cache pins")
	}
}

func TestFetchNewTipNegotiatesExistingPrivatePinsWithoutDuplicatingHistory(t *testing.T) {
	f := realFetch(t, false, false)
	if err := f.manager.Fetch(context.Background(), 77, "owner/repo", f.candidate, f.base, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.source, "source.txt"), []byte("new tip\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fetchFixtureGit(t, f.source, "commit", "--quiet", "-am", "new tip")
	next := fetchFixtureGit(t, f.source, "rev-parse", "HEAD")
	if err := f.manager.Fetch(context.Background(), 77, "owner/repo", next, f.base, ""); err != nil {
		t.Fatal(err)
	}
	calls := f.fetchCalls(t)
	if len(calls) != 2 {
		t.Fatalf("want one cold and one incremental fetch, got %d", len(calls))
	}
	for _, want := range []string{"refs/firecontroller/cache/candidate:" + f.candidate, "refs/firecontroller/cache/base:" + f.base} {
		if !strings.Contains(strings.Join(calls[1].PriorRefs, "\n"), want) {
			t.Fatal("new fetch had no retained exact negotiation pin")
		}
	}
	counts := fetchFixtureGit(t, f.source, "--git-dir="+f.cache, "count-objects", "-v")
	for _, line := range strings.Split(counts, "\n") {
		if strings.HasPrefix(line, "in-pack: ") {
			n, _ := strconv.Atoi(strings.TrimPrefix(line, "in-pack: "))
			if n != 9 {
				t.Fatalf("three one-file commits should retain nine distinct packed objects, got %d", n)
			}
		}
	}
	if err := f.manager.Fetch(context.Background(), 77, "owner/repo", next, f.base, ""); err != nil {
		t.Fatal(err)
	}
	if len(f.fetchCalls(t)) != 2 {
		t.Fatal("same verified tip fetched again")
	}
}

func TestFetchCancellationTerminatesOwnedBackgroundDescendants(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix process groups required")
	}
	for _, test := range []struct {
		name     string
		deadline bool
	}{
		{"fetch-timeout", true}, {"fetch-exit", false}, {"repack-timeout", true}, {"repack-exit", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			deadline := test.deadline
			dir := t.TempDir()
			marker := filepath.Join(dir, "descendant-survived")
			started := filepath.Join(dir, "descendant-started")
			release := filepath.Join(dir, "release-descendant")
			behavior := fmt.Sprintf(`sh -c 'echo "$$" > "$1"; n=0; while [ ! -e "$2" ] && [ "$n" -lt 300 ]; do sleep 0.01; n=$((n+1)); done; [ -e "$2" ] && echo survived > "$3"' sh %s %s %s </dev/null >/dev/null 2>&1 &
while [ ! -s %s ]; do sleep 0.01; done`, fixtureShellQuote(started), fixtureShellQuote(release), fixtureShellQuote(marker), fixtureShellQuote(started))
			if deadline {
				behavior += "; sleep 30"
			}
			f := newFetchFixture(t, behavior)
			ctx := context.Background()
			cancel := func() {}
			if deadline {
				ctx, cancel = context.WithTimeout(ctx, time.Second)
			}
			defer cancel()
			var err error
			repack := strings.HasPrefix(test.name, "repack")
			if repack {
				// Maintenance uses the local Git runner and releases the fetch gate on return.
				if err := os.WriteFile(f.manager.git, []byte("#!/bin/sh\n"+behavior+"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				_, err = f.manager.output(ctx, dir, "repack", "-d")
			} else {
				err = f.fetch(ctx, 88, "owner/repo", f.candidate, f.base, "")
			}
			if deadline {
				if !errors.Is(err, context.DeadlineExceeded) || !repack && !errors.Is(err, errMaterialize) {
					t.Fatalf("deadline not retained: %v", err)
				}
			} else if err != nil && (repack || !errors.Is(err, errCacheWriterUnproven)) {
				t.Fatal(err)
			}
			// An unreaped descendant may have stopped executing without providing
			// the positive absence receipt needed to clear a fetch's retained hold.
			// This test still requires cessation and a real persistent hold, not
			// success or permission to reuse the cache on ambiguous evidence.
			heldFetch := !repack && !deadline && errors.Is(err, errCacheWriterUnproven)
			if _, err := os.Stat(started); err != nil {
				t.Fatalf("the owned descendant never started: %v", err)
			}
			data, err := os.ReadFile(started)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil || pid <= 0 {
				t.Fatal("missing descendant PID")
			}
			// Observe exit before releasing the marker check. A zombie has
			// stopped executing even if its adoptive parent has not reaped it.
			for deadline := time.Now().Add(time.Second); ; time.Sleep(10 * time.Millisecond) {
				output, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
				state := strings.TrimSpace(string(output))
				var exit *exec.ExitError
				if errors.As(err, &exit) && exit.ExitCode() == 1 && state == "" && len(exit.Stderr) == 0 {
					break
				}
				if err != nil || state == "" {
					t.Fatalf("cannot observe descendant %d: %v", pid, err)
				}
				if strings.HasPrefix(state, "Z") {
					break
				}
				if time.Now().After(deadline) {
					t.Errorf("descendant %d still running", pid)
					break
				}
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			time.Sleep(150 * time.Millisecond)
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("owned descendant survived Git command: %v", err)
			}
			if heldFetch {
				hold, err := f.manager.readCacheWriterHold(88)
				if err != nil || hold == nil {
					t.Fatalf("unproven writer did not retain a readable hold: %v", err)
				}
			}
		})
	}
}

func TestFetchNegotiatesFromEarlierPinsWhenHistoriesAlternate(t *testing.T) {
	f := realFetch(t, false, false)
	fetch := func(candidate, base string) {
		t.Helper()
		if err := f.manager.Fetch(t.Context(), 77, "owner/repo", candidate, base, ""); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.source, "source.txt"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		fetchFixtureGit(t, f.source, "add", "source.txt")
		fetchFixtureGit(t, f.source, "commit", "--quiet", "-m", text)
		return fetchFixtureGit(t, f.source, "rev-parse", "HEAD")
	}
	fetch(f.candidate, f.base)
	fetchFixtureGit(t, f.source, "checkout", "--quiet", "--orphan", "separate")
	other := commit("separate history\n")
	fetch(other, other)
	fetchFixtureGit(t, f.source, "checkout", "--quiet", "--detach", f.candidate)
	next := commit("first history again\n")
	fetch(next, next)
	calls := f.fetchCalls(t)
	if last := strings.Join(calls[len(calls)-1].PriorRefs, "\n"); !strings.Contains(last, recentPinRefs+f.candidate+":"+f.candidate) {
		t.Fatal("returning to the first history had no pin of it to negotiate from", last)
	}
	// Exactly the new commit, tree and blob came down, not the history again.
	newest, size := "", 0
	packs := fixturePackPaths(t, f.cache, ".idx")
	for _, pack := range packs {
		listed := fetchFixtureGit(t, f.source, "verify-pack", "-v", pack)
		if strings.Contains(listed, next) {
			newest, size = pack, strings.Count(listed, " commit ")
		}
	}
	if newest == "" || size != 1 {
		t.Fatal("alternating fetch downloaded retained history again", newest, size)
	}
}

func TestFetchKeepsABoundedNumberOfRecentPins(t *testing.T) {
	f := realFetch(t, true, true)
	gitDir := "--git-dir=" + f.cache
	old := time.Now().Add(-time.Hour)
	tree := fetchFixtureGit(t, f.source, gitDir, "rev-parse", f.base+"^{tree}")
	for i := range recentPinLimit + 3 {
		sha := fetchFixtureGit(t, f.source, gitDir, "commit-tree", tree, "-m", strconv.Itoa(i))
		fetchFixtureGit(t, f.source, gitDir, "update-ref", recentPinRefs+sha, sha)
		if err := os.Chtimes(filepath.Join(f.cache, recentPinRefs, sha), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", f.candidate, f.base, ""); err != nil {
		t.Fatal(err)
	}
	refs := fetchFixtureGit(t, f.source, gitDir, "for-each-ref", "--format=%(objectname)", recentPinRefs)
	if n := len(strings.Fields(refs)); n != recentPinLimit || !strings.Contains(refs, f.candidate) || !strings.Contains(refs, f.base) {
		t.Fatal("recent pins are unbounded or dropped the newest", n)
	}
}

func TestFetchRecentPinRefreshFailureStillPrunesOlderPins(t *testing.T) {
	f := realFetch(t, true, true)
	gitDir := "--git-dir=" + f.cache
	old := time.Now().Add(-2 * time.Hour)
	tree := fetchFixtureGit(t, f.source, gitDir, "rev-parse", f.base+"^{tree}")
	for i := range recentPinLimit + 3 {
		sha := fetchFixtureGit(t, f.source, gitDir, "commit-tree", tree, "-m", strconv.Itoa(i))
		fetchFixtureGit(t, f.source, gitDir, "update-ref", recentPinRefs+sha, sha)
		if err := os.Chtimes(filepath.Join(f.cache, recentPinRefs, sha), old.Add(time.Hour), old.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	fetchFixtureGit(t, f.source, gitDir, "update-ref", recentPinRefs+f.base, f.base)
	basePin := filepath.Join(f.cache, recentPinRefs, f.base)
	if err := os.Chtimes(basePin, old, old); err != nil {
		t.Fatal(err)
	}
	lock := basePin + ".lock"
	const retained = "existing fixture lock"
	if err := os.WriteFile(lock, []byte(retained), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Fetch(t.Context(), 77, "owner/repo", f.candidate, f.base, ""); err != nil {
		t.Fatal(err)
	}
	refs := fetchFixtureGit(t, f.source, gitDir, "for-each-ref", "--format=%(objectname)", recentPinRefs)
	if n := len(strings.Fields(refs)); n != recentPinLimit || !strings.Contains(refs, f.candidate) || !strings.Contains(refs, f.base) {
		t.Fatal("recent pins are unbounded or dropped the current comparison", n)
	}
	if got, err := os.ReadFile(lock); err != nil || string(got) != retained {
		t.Fatalf("existing lock changed: %q %v", got, err)
	}
}
