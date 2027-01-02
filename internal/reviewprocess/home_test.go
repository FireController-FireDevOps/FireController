package reviewprocess

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func requireIsolatedHomeTestPlatform(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("isolated HOME requires a supported shared lease platform")
	}
}

func newIsolatedHomeFixture(t *testing.T) processFixture {
	t.Helper()
	requireIsolatedHomeTestPlatform(t)
	return newProcessFixture(t)
}

func TestIsolatedHomesKeepRunsApartAndKeepLogin(t *testing.T) {
	f := newIsolatedHomeFixture(t)
	shared := filepath.Join(f.dir, "shared-home")
	if err := os.MkdirAll(filepath.Join(shared, ".coderabbit"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"auth.json": `{"token":"old"}`, "machine-id": "machine", "stats.json": `{"shared":true}`} {
		if err := os.WriteFile(filepath.Join(shared, ".coderabbit", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seen := filepath.Join(f.dir, "seen")
	if err := os.Mkdir(seen, 0o700); err != nil {
		t.Fatal(err)
	}
	// Each run sees the exact expected copied login, writes its own stats and refreshes login.
	expectedLogin := filepath.Join(f.dir, "expected-login")
	script := fmt.Sprintf(`test "$(cat "$HOME/.coderabbit/auth.json")" = "$(cat %s)" || exit 9
test -f "$HOME/.coderabbit/machine-id" || exit 9
test ! -e "$HOME/.coderabbit/stats.json" || exit 9
case "$XDG_CACHE_HOME" in "$HOME"/*) ;; *) exit 9;; esac
printf '%%s' "$HOME" > %s/$$
printf '{"run":true}' > "$HOME/.coderabbit/stats.json"
printf '{"token":"new"}' > "$HOME/.coderabbit/auth.json"
printf '%%s' %s`, fixtureShellQuote(expectedLogin), fixtureShellQuote(seen), fixtureShellQuote(usageJSON("owner/repo", "owner", 4, 5, 12000, 3600000)))
	r, err := New(f.manager, f.executable(t, script), map[string]string{"HOME": shared, "XDG_CACHE_HOME": filepath.Join(shared, ".cache")}, WithIsolatedHomes(filepath.Join(f.dir, "homes")))
	if err != nil {
		t.Fatal(err)
	}
	// Same-workspace usage is fenced to the latest query, so run in sequence.
	for _, expected := range []string{`{"token":"old"}`, `{"token":"new"}`, `{"token":"new"}`} {
		if err := os.WriteFile(expectedLogin, []byte(expected), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Usage(context.Background(), f.workspace, "owner/repo", "owner"); err != nil {
			t.Fatal(err)
		}
	}
	homes, _ := os.ReadDir(seen)
	distinct := map[string]bool{}
	for _, h := range homes {
		data, _ := os.ReadFile(filepath.Join(seen, h.Name()))
		distinct[string(data)] = true
		if _, err := os.Stat(string(data)); !os.IsNotExist(err) {
			t.Fatal("run home not removed", string(data))
		}
	}
	if len(distinct) != 3 {
		t.Fatal("runs shared a home", distinct)
	}
	if data, _ := os.ReadFile(filepath.Join(shared, ".coderabbit", "stats.json")); string(data) != `{"shared":true}` {
		t.Fatal("shared stats touched", string(data))
	}
	if data, _ := os.ReadFile(filepath.Join(shared, ".coderabbit", "auth.json")); string(data) != `{"token":"new"}` {
		t.Fatal("refreshed login lost", string(data))
	}
}

func TestIsolatedHomesRequireConfiguredHome(t *testing.T) {
	f := newProcessFixture(t)
	if _, err := New(f.manager, f.executable(t, "exit 0"), nil, WithIsolatedHomes(filepath.Join(f.dir, "homes"))); !errorCode(err, "configuration_invalid") {
		t.Fatal("isolation without a HOME accepted", err)
	}
}

func TestIsolatedHomeRetainsNewMachineIDWithoutReplacingNewerFile(t *testing.T) {
	for _, concurrent := range []bool{false, true} {
		t.Run(fmt.Sprint(concurrent), func(t *testing.T) {
			f := newIsolatedHomeFixture(t)
			shared := filepath.Join(f.dir, "empty-profile")
			r, err := New(f.manager, f.executable(t, "exit 0"), map[string]string{"HOME": shared}, WithIsolatedHomes(filepath.Join(f.dir, "homes")))
			if err != nil {
				t.Fatal(err)
			}
			env, release, err := r.prepareHome()
			if err != nil {
				t.Fatal(err)
			}
			home := ""
			for _, e := range env {
				if value, ok := strings.CutPrefix(e, "HOME="); ok {
					home = value
				}
			}
			if home == "" {
				t.Fatal("missing isolated home")
			}
			name := ".coderabbit/machine-id"
			if err := writeAtomic(filepath.Join(home, name), []byte("local-machine")); err != nil {
				t.Fatal(err)
			}
			want := "local-machine"
			if concurrent {
				want = "other-machine"
				if err := writeAtomic(filepath.Join(shared, name), []byte(want)); err != nil {
					t.Fatal(err)
				}
			}
			release(true, true)
			if data, err := os.ReadFile(filepath.Join(shared, name)); err != nil || string(data) != want {
				t.Fatalf("shared machine ID: got %q, %v; want %q", data, err, want)
			}
			if _, err := os.Stat(home); !os.IsNotExist(err) {
				t.Fatal("finished run home was not removed", err)
			}
		})
	}
}

func TestIsolatedHomeWritebackDiagnosticDoesNotChangeReviewCapture(t *testing.T) {
	f := newIsolatedHomeFixture(t)
	shared := filepath.Join(f.dir, "private-shared-home")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	// The two private refreshes are valid. The shared directory becomes
	// unwritable as a directory only after preparation, so both publications fail.
	script := fmt.Sprintf(`set -e
if [ "$1" = usage ]; then printf '%%s' %s; exit 0; fi
mkdir "$HOME/.coderabbit"
printf '{"token":"private-refreshed-token"}' > "$HOME/.coderabbit/auth.json"
printf 'private-machine-id' > "$HOME/.coderabbit/machine-id"
printf 'occupied' > %s
printf 'retained stdout'
printf 'retained stderr' >&2
exit 7`, fixtureShellQuote(usageJSON("owner/repo", "owner", 4, 5, 12000, 3600000)), fixtureShellQuote(filepath.Join(shared, ".coderabbit")))
	root := filepath.Join(f.dir, "homes")
	r, err := New(f.manager, f.executable(t, script), map[string]string{"HOME": shared}, WithIsolatedHomes(root))
	if err != nil {
		t.Fatal(err)
	}

	logs := captureLogs(t)

	if _, err := r.Usage(context.Background(), f.workspace, "owner/repo", "owner"); err != nil {
		t.Fatal("usage fixture did not establish a review permit", err)
	}
	capture, err := r.Review(context.Background(), f.workspace)
	if err != nil || !capture.Started || !capture.Exited || capture.ExitCode != 7 ||
		string(capture.Stdout) != "retained stdout" || string(capture.Stderr) != "retained stderr" {
		t.Fatal("local persistence failure changed the provider capture", err)
	}
	if got := logs.String(); strings.Count(got, "reason=login_writeback_failed") != 1 ||
		strings.Contains(got, shared) || strings.Contains(got, "private-refreshed-token") ||
		strings.Contains(got, "private-machine-id") || strings.Contains(got, ".coderabbit") {
		t.Fatal("expected one sanitized writeback warning")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("private run home was not released", err)
	}
}

func TestIsolatedHomesPreservePeerAndUnprovenHomesAcrossStartup(t *testing.T) {
	f := newIsolatedHomeFixture(t)
	shared, root := filepath.Join(f.dir, "shared-home"), filepath.Join(f.dir, "homes")
	executable := f.executable(t, "exit 0")
	newRunner := func() *Runner {
		t.Helper()
		r, err := New(f.manager, executable, map[string]string{"HOME": shared}, WithIsolatedHomes(root))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	homeFromEnv := func(env []string) string {
		t.Helper()
		for _, e := range env {
			if home, ok := strings.CutPrefix(e, "HOME="); ok && home != "" {
				return home
			}
		}
		t.Fatal("missing isolated home")
		return ""
	}
	first := newRunner()
	firstEnv, firstRelease, err := first.prepareHome()
	if err != nil {
		t.Fatal(err)
	}
	firstHome := homeFromEnv(firstEnv)
	peerFile := filepath.Join(firstHome, "owned-state")
	if err := os.WriteFile(peerFile, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}

	second := newRunner()
	secondEnv, secondRelease, err := second.prepareHome()
	if err != nil {
		t.Fatal(err)
	}
	secondHome := homeFromEnv(secondEnv)
	if secondHome == firstHome {
		t.Fatal("runners shared an owned home")
	}
	if data, err := os.ReadFile(peerFile); err != nil || string(data) != "first" {
		t.Fatal("second runner startup removed the first runner's owned state", err)
	}
	secondRelease(false, false)
	firstRelease(true, true)
	if _, err := os.Stat(firstHome); !os.IsNotExist(err) {
		t.Fatal("first runner did not release its own exited home", err)
	}

	_ = newRunner()
	if _, err := os.Stat(secondHome); err != nil {
		t.Fatal("a new runner reclaimed a home without process exit proof", err)
	}
}

func TestIsolatedHomePeerStartupLeavesRunningChildHome(t *testing.T) {
	f := newIsolatedHomeFixture(t)
	root, shared := filepath.Join(f.dir, "homes"), filepath.Join(f.dir, "shared")
	if err := writeAtomic(filepath.Join(shared, ".coderabbit", "machine-id"), []byte("existing")); err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(f.dir, "release-child")
	executable := f.executable(t, fmt.Sprintf(`set -e
while [ ! -f %s ]; do sleep 0.01; done
cat "$HOME/.coderabbit/machine-id"`, fixtureShellQuote(release)))
	newRunner := func() (*Runner, error) {
		return New(f.manager, executable, map[string]string{"HOME": shared}, WithIsolatedHomes(root))
	}
	first, err := newRunner()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := first.run(ctx, f.dir, nil, 128, 128, func(time.Time) {
		if _, err := newRunner(); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Error(err)
		}
	})
	if result.err != nil || !result.capture.Started || !result.capture.Exited ||
		result.capture.ExitCode != 0 || string(result.capture.Stdout) != "existing" {
		t.Fatal("peer startup disturbed the running child's private home", result.err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("the exited child's owned home was not released", err)
	}
}

func TestIsolatedHomeTreatsObservedSharedLoginLinksAsReadOnly(t *testing.T) {
	for _, test := range []struct {
		name    string
		atCopy  bool
		parent  bool
		changed bool
		removed bool
	}{
		{name: "linked-file", atCopy: true, changed: true},
		{name: "linked-parent", atCopy: true, parent: true, changed: true},
		{name: "link-appears", changed: true},
		{name: "link-becomes-regular", atCopy: true, changed: true, removed: true},
		{name: "unchanged-link", atCopy: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newIsolatedHomeFixture(t)
			shared := filepath.Join(f.dir, "shared-private")
			configDir := filepath.Join(shared, ".coderabbit")
			configPath := filepath.Join(configDir, "auth.json")
			externalDir := filepath.Join(f.dir, "external-private")
			externalPath := filepath.Join(externalDir, "auth.json")
			const original = `{"token":"private-existing"}`
			const refreshed = `{"token":"private-refresh"}`
			if err := writeAtomic(externalPath, []byte(original)); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(shared, 0o700); err != nil {
				t.Fatal(err)
			}
			if !test.parent {
				if err := os.MkdirAll(configDir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			link, bound := configPath, externalPath
			if test.parent {
				link, bound = configDir, externalDir
			}
			if test.atCopy {
				if err := os.Symlink(bound, link); err != nil {
					t.Skip("symbolic links unavailable")
				}
			} else if err := writeAtomic(configPath, []byte(original)); err != nil {
				t.Fatal(err)
			}
			r, err := New(f.manager, f.executable(t, "exit 0"), map[string]string{"HOME": shared}, WithIsolatedHomes(filepath.Join(f.dir, "homes")))
			if err != nil {
				t.Fatal(err)
			}
			env, done, err := r.prepareHome()
			if err != nil {
				t.Fatal(err)
			}
			home := ""
			for _, value := range env {
				if path, ok := strings.CutPrefix(value, "HOME="); ok {
					home = path
				}
			}
			if home == "" {
				t.Fatal("private copy missing")
			}
			runPath := filepath.Join(home, ".coderabbit", "auth.json")
			if data, err := os.ReadFile(runPath); err != nil || string(data) != original {
				t.Fatal("existing input was not copied into the private home", err)
			}
			if test.changed {
				if err := writeAtomic(runPath, []byte(refreshed)); err != nil {
					t.Fatal(err)
				}
			}
			if !test.atCopy || test.removed {
				if err := os.Remove(configPath); err != nil {
					t.Fatal(err)
				}
			}
			if test.removed {
				if err := writeAtomic(configPath, []byte(original)); err != nil {
					t.Fatal(err)
				}
			} else if !test.atCopy {
				if err := os.Symlink(bound, link); err != nil {
					t.Skip("symbolic links unavailable")
				}
			}

			logs := captureLogs(t)
			done(true, true)
			if !test.removed {
				if current, err := os.Readlink(link); err != nil || current != bound {
					t.Fatal("configured symlink was not preserved", err)
				}
			}
			for _, path := range []string{configPath, externalPath} {
				if data, err := os.ReadFile(path); err != nil || string(data) != original {
					t.Fatal("shared input was unexpectedly rewritten", err)
				}
			}
			want := 0
			if test.changed {
				want = 1
			}
			got := logs.String()
			if strings.Count(got, "reason=login_writeback_link_read_only") != want ||
				strings.Contains(got, filepath.Base(shared)) || strings.Contains(got, filepath.Base(externalDir)) ||
				strings.Contains(got, "private-existing") || strings.Contains(got, "private-refresh") {
				t.Fatal("unexpected or unsafe linked-input diagnostic")
			}
		})
	}
}

// A rate-limited run can rotate its login before exiting non-zero: that new
// login must still reach the shared home. A run that leaves a logged-out or
// emptied login must not replace the good one, whatever its exit code.
func TestLoginStillHeldPreservesNumericAndBooleanFields(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		want                bool
	}{
		{"changed values", `{"count":1,"enabled":true}`, `{"count":2,"enabled":false}`, true},
		{"missing number", `{"count":1,"enabled":true}`, `{"enabled":true}`, false},
		{"missing boolean", `{"count":1,"enabled":false}`, `{"count":1}`, false},
		{"number changed type", `{"count":1}`, `{"count":"1"}`, false},
		{"boolean changed type", `{"enabled":true}`, `{"enabled":1}`, false},
		{"nested scalar changed", `{"items":[{"count":1,"enabled":false}]}`, `{"items":[{"count":0,"enabled":true}]}`, true},
		{"nested scalar missing", `{"items":[{"count":1,"enabled":false}]}`, `{"items":[{"count":1}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loginStillHeld([]byte(tc.before), []byte(tc.after)); got != tc.want {
				t.Fatalf("scalar field preservation = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLoginStillHeldPreservesArrayFields(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		want                bool
	}{
		{"array values updated", `{"values":["before",{"nested":"before"}]}`, `{"values":["after",{"nested":"after"}]}`, true},
		{"array extended", `{"values":[{"nested":"before"}]}`, `{"values":[{"nested":"after"},"extra"]}`, true},
		{"array absent", `{"values":["before"]}`, `{"other":true}`, false},
		{"array shortened", `{"values":["before","another"]}`, `{"values":["after"]}`, false},
		{"array replaced", `{"values":["before"]}`, `{"values":{"value":"after"}}`, false},
		{"string lost", `{"values":["before"]}`, `{"values":[""]}`, false},
		{"object field lost", `{"values":[{"nested":"before"}]}`, `{"values":[{}]}`, false},
		{"nested array field lost", `{"values":[["before"]]}`, `{"values":[[]]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loginStillHeld([]byte(tc.before), []byte(tc.after)); got != tc.want {
				t.Fatalf("field preservation = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestIsolatedHomeLoginWritebackOnAnyExitKeepsOnlyCompleteLogins(t *testing.T) {
	for _, tc := range []struct {
		name, written, want string
		exit                int
		nested              bool
	}{
		{"rotated before rate limit", `{"accessToken":"rotated","expiresAt":"later"}`, `{"accessToken":"rotated","expiresAt":"later"}`, 1, false},
		{"rotated on success", `{"accessToken":"rotated","expiresAt":"later"}`, `{"accessToken":"rotated","expiresAt":"later"}`, 0, false},
		{"logged out", `{"accessToken":"","expiresAt":"later"}`, `{"accessToken":"old","expiresAt":"soon"}`, 1, false},
		{"credential dropped", `{"expiresAt":"later"}`, `{"accessToken":"old","expiresAt":"soon"}`, 0, false},
		{"emptied", `{}`, `{"accessToken":"old","expiresAt":"soon"}`, 1, false},
		{"truncated", `{"accessToken":"rot`, `{"accessToken":"old","expiresAt":"soon"}`, 1, false},
		{"nested credential rotated", `{"session":{"refreshToken":"new"}}`, `{"session":{"refreshToken":"new"}}`, 1, true},
		{"nested credential emptied", `{"session":{"refreshToken":""}}`, `{"session":{"refreshToken":"old"}}`, 1, true},
		{"nested credential dropped", `{"session":{}}`, `{"session":{"refreshToken":"old"}}`, 1, true},
		{"nested object dropped", `{"other":"x"}`, `{"session":{"refreshToken":"old"}}`, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := `{"accessToken":"old","expiresAt":"soon"}`
			if tc.nested {
				original = `{"session":{"refreshToken":"old"}}`
			}
			f := newIsolatedHomeFixture(t)
			shared := filepath.Join(f.dir, "shared-home")
			if err := os.MkdirAll(filepath.Join(shared, ".coderabbit"), 0o700); err != nil {
				t.Fatal(err)
			}
			auth := filepath.Join(shared, ".coderabbit", "auth.json")
			if err := os.WriteFile(auth, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf(`if [ "$1" = usage ]; then printf '%%s' %q; exit 0; fi
printf '%%s' %q > "$HOME/.coderabbit/auth.json"
printf 'Rate limit exceeded' >&2
exit %d`, usageJSON("owner/repo", "owner", 4, 5, 12000, 3600000), tc.written, tc.exit)
			r, err := New(f.manager, f.executable(t, script), map[string]string{"HOME": shared}, WithIsolatedHomes(filepath.Join(f.dir, "homes")))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Usage(context.Background(), f.workspace, "owner/repo", "owner"); err != nil {
				t.Fatal(err)
			}
			capture, err := r.Review(context.Background(), f.workspace)
			if err != nil || !capture.Exited || capture.ExitCode != tc.exit {
				t.Fatal("review fixture did not exit as planned", err, capture.ExitCode)
			}
			if data, _ := os.ReadFile(auth); string(data) != tc.want {
				t.Fatalf("shared login = %s, want %s", data, tc.want)
			}
		})
	}
}

func TestIsolatedHomeReportsALoginItCannotReadBack(t *testing.T) {
	requireIsolatedHomeTestPlatform(t)
	r := &Runner{home: t.TempDir(), homeRoot: t.TempDir()}
	env, release, err := r.prepareHome()
	if err != nil {
		t.Fatal(err)
	}
	var home string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "HOME="); ok {
			home = value
		}
	}
	// Not a regular file, so reading it fails for root as well.
	if err := os.MkdirAll(filepath.Join(home, ".coderabbit", "auth.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	release(true, true)
	if got := logs.String(); strings.Count(got, "reason=login_writeback_failed") != 1 || strings.Contains(got, home) {
		t.Fatalf("want one warning without private paths, got %q", got)
	}
}

func TestIsolatedHomesNormalizesOrdinaryRoot(t *testing.T) {
	requireIsolatedHomeTestPlatform(t)
	root := filepath.Join(t.TempDir(), "homes")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	separator := string(filepath.Separator)
	configured := root + separator + "." + separator
	r := &Runner{home: t.TempDir()}
	if err := WithIsolatedHomes(configured)(r); err != nil {
		t.Fatal("ordinary isolated root rejected", err)
	}
	if r.homeRoot != root {
		t.Fatalf("home root was not normalized: %q", r.homeRoot)
	}
}

func TestIsolatedHomesRefuseAParentStepInTheRoot(t *testing.T) {
	f := newProcessFixture(t)
	root := f.dir + "/link/../homes"
	if _, err := New(f.manager, f.executable(t, "exit 0"), map[string]string{"HOME": root}, WithIsolatedHomes(filepath.Join(f.dir, "homes"))); !errorCode(err, "configuration_invalid") {
		t.Fatal("a shared HOME with a parent step was accepted", err)
	}
	if _, err := New(f.manager, f.executable(t, "exit 0"), map[string]string{"HOME": f.dir}, WithIsolatedHomes(root)); !errorCode(err, "configuration_invalid") {
		t.Fatal("a root with a parent step was accepted", err)
	}
	if _, err := os.Lstat(filepath.Join(f.dir, "homes")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused root was created", err)
	}
}

// The retry answers in time; only releasing its home runs past the deadline.
func TestUsageKeepsARetryAnsweredBeforeTheDeadline(t *testing.T) {
	f := newIsolatedHomeFixture(t)
	shared := filepath.Join(f.dir, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	first, second := filepath.Join(f.dir, "first"), filepath.Join(f.dir, "second")
	ready := filepath.Join(f.dir, "ready")
	failed := `{"type":"status","phase":"usage","status":"unavailable","organization":"owner","includedReviews":{"state":"unavailable","reason":"lookup_failed"},"billingPeriod":{"state":"unavailable","reason":"lookup_failed"}}`
	script := fmt.Sprintf(`if [ -e %s ]; then : > %s; while [ ! -e %s ]; do sleep 0.01; done; printf '%%s' %s; exit 0; fi
: > %s; printf '%%s' %s; exit 1`, fixtureShellQuote(first), fixtureShellQuote(second), fixtureShellQuote(ready), fixtureShellQuote(usageJSON("owner/repo", "owner", 1, 3, 0, 3600000)), fixtureShellQuote(first), fixtureShellQuote(failed))
	r, err := New(f.manager, f.executable(t, script), map[string]string{"HOME": shared}, WithIsolatedHomes(filepath.Join(f.dir, "homes")), WithUsageTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var usage Usage
	done := make(chan struct{})
	go func() {
		defer close(done)
		usage, err = r.Usage(t.Context(), f.workspace, "owner/repo", "owner")
	}()
	for {
		if _, statErr := os.Stat(second); statErr == nil {
			break
		}
		select {
		case <-done:
			t.Fatal("the retry never ran", err)
		case <-time.After(time.Millisecond):
		}
	}
	func() {
		r.homeMu.Lock()
		defer r.homeMu.Unlock()
		if err := os.WriteFile(ready, nil, 0600); err != nil {
			t.Fatal(err)
		}
		// The command budget started before the retry. Wait out that full
		// budget after letting it finish, holding only the release lock.
		select {
		case <-done:
			t.Fatal("usage returned before releasing the retry home")
		case <-time.After(r.usageTimeout):
		}
	}()
	<-done
	if err != nil || usage.Remaining != 1 {
		t.Fatal("an answer received in time was dropped", usage, err)
	}
}
