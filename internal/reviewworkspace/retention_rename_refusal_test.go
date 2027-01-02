package reviewworkspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The prune-only fixtures construct their owned directory layout directly.
func fixturePruneManager(t *testing.T, root string) *Manager {
	t.Helper()
	identity, err := captureCheckoutRootIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	return &Manager{root: root, checkoutRootIdentity: identity}
}

func TestPruneContinuesAfterConfirmedLocalRenameRefusal(t *testing.T) {
	type testCase struct {
		name string
		err  error
		want int
	}
	cases := []testCase{{"permission", os.ErrPermission, 1}, {"systemic", errors.New("synthetic storage failure"), 0}}
	if runtime.GOOS == "windows" {
		cases = append(cases, testCase{"sharing violation", syscall.Errno(32), 1})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "isolated")
			workspaces := filepath.Join(dir, "workspaces")
			for _, path := range []string{dir, filepath.Join(dir, "repositories"), workspaces} {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			ids := []string{"review_attempt_" + strings.Repeat("1", 32), "review_attempt_" + strings.Repeat("2", 32)}
			for _, id := range ids {
				if err := os.Mkdir(filepath.Join(workspaces, id), 0700); err != nil {
					t.Fatal(err)
				}
			}
			var blocked string
			checked := make(map[string]int)
			m := fixturePruneManager(t, dir)
			n, err := m.pruneWithRename(t.Context(), func(_ context.Context, id string) (bool, error) { checked[id]++; return true, nil }, func(root *os.Root, name, target string) error {
				if blocked == "" {
					blocked = name
					return &os.LinkError{Op: "rename", Old: name, New: target, Err: tc.err}
				}
				return root.Rename(name, target)
			})
			if n != tc.want || !errors.Is(err, tc.err) || len(checked) != tc.want+1 || checked[blocked] != 1 {
				t.Fatalf("removed=%d err=%v authorization checks=%v", n, err, checked)
			}
			for _, id := range ids {
				_, err := os.Lstat(filepath.Join(workspaces, id))
				if id == blocked || tc.want == 0 {
					if err != nil {
						t.Fatalf("untouched checkout %q missing: %v", id, err)
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("independent checkout %q not removed: %v", id, err)
				}
				if _, err := os.Lstat(filepath.Join(workspaces, ".retired-"+id)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected retired path for %q: %v", id, err)
				}
			}
		})
	}
}

func TestPruningMaintenanceRunsOnlyAfterNonfatalSweep(t *testing.T) {
	storageErr := errors.New("synthetic storage failure")
	maintenanceErr := errors.New("synthetic maintenance failure")
	for _, tc := range []struct {
		name     string
		wantCall bool
		wantErr  error
	}{
		{"local refusal", true, os.ErrPermission},
		{"local and maintenance failures", true, maintenanceErr},
		{"local then storage failure", false, storageErr},
		{"marker returned by authorization callback", false, os.ErrPermission},
		{"cancelled after local refusal", false, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "isolated")
			workspaces := filepath.Join(root, "workspaces")
			dirs := []string{root, filepath.Join(root, "repositories"), workspaces,
				filepath.Join(workspaces, "review_attempt_"+strings.Repeat("3", 32)),
				filepath.Join(workspaces, "review_attempt_"+strings.Repeat("4", 32))}
			for _, dir := range dirs {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			m := fixturePruneManager(t, root)
			pass, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			renames := 0
			authorized := 0
			maintenanceCalled := false
			prior := &checkoutRefusal{cause: os.ErrPermission}
			err, cacheAllowed := m.runPrunePass(pass, func(context.Context, string) (bool, error) {
				authorized++
				if authorized == 2 && tc.name == "marker returned by authorization callback" {
					return false, prior
				}
				return true, nil
			}, func(got context.Context) error {
				if got != pass || got.Err() != nil {
					t.Fatal("maintenance was not given the live original pass")
				}
				maintenanceCalled = true
				if tc.wantErr == maintenanceErr {
					return maintenanceErr
				}
				return nil
			}, func(r *os.Root, name, target string) error {
				renames++
				if renames == 1 {
					return os.ErrPermission
				}
				if tc.wantErr == storageErr {
					return storageErr
				}
				if tc.wantErr == context.Canceled {
					cancel()
					return os.ErrPermission
				}
				return r.Rename(name, target)
			})
			if maintenanceCalled != tc.wantCall || !errors.Is(err, tc.wantErr) {
				t.Fatalf("maintenance=%t err=%v", maintenanceCalled, err)
			}
			if cacheAllowed != (tc.name == "local refusal") {
				t.Fatalf("independent cache eligibility=%t after %s", cacheAllowed, tc.name)
			}
			if tc.wantCall && !errors.Is(err, os.ErrPermission) {
				t.Fatal("lost original cleanup signal", err)
			}
		})
	}
}

func TestPruningSuccessfulSweepPermitsCacheMaintenance(t *testing.T) {
	root := filepath.Join(t.TempDir(), "isolated")
	for _, dir := range []string{root, filepath.Join(root, "repositories"), filepath.Join(root, "workspaces")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	m := fixturePruneManager(t, root)
	err, cacheAllowed := m.runPrunePass(t.Context(), func(context.Context, string) (bool, error) {
		t.Fatal("empty fixture should not require eligibility")
		return false, nil
	}, nil, (*os.Root).Rename)
	if err != nil || !cacheAllowed {
		t.Fatalf("empty successful sweep: cache=%t err=%v", cacheAllowed, err)
	}
}

// Retired trees come first in every sweep, so one stuck tree must not stop the rest.
func TestPruneContinuesPastARetiredTreeItCannotRemove(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions do not refuse this user")
	}
	root := filepath.Join(t.TempDir(), "isolated")
	workspaces := filepath.Join(root, "workspaces")
	stuck := filepath.Join(workspaces, ".retired-review_attempt_"+strings.Repeat("1", 32))
	locked := filepath.Join(stuck, "locked")
	next := filepath.Join(workspaces, "review_attempt_"+strings.Repeat("2", 32))
	for _, path := range []string{root, filepath.Join(root, "repositories"), workspaces, stuck, locked, next} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(locked, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	m := fixturePruneManager(t, root)
	n, err := m.Prune(t.Context(), func(context.Context, string) (bool, error) { return true, nil })
	if n != 1 || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("removed=%d err=%v", n, err)
	}
	if _, err := os.Lstat(next); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a stuck tree stopped the next checkout's cleanup", err)
	}
	if _, err := os.Lstat(stuck); err != nil {
		t.Fatal("the stuck tree vanished", err)
	}
}

// A checkout that stays stuck must not let the source caches grow for ever.
func TestCacheRepackRunsWhileACheckoutStaysStuck(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions do not refuse this user")
	}
	dir := t.TempDir()
	root, marker := filepath.Join(dir, "isolated"), filepath.Join(dir, "repacked")
	packs := filepath.Join(root, "repositories", "1.git", "objects", "pack")
	locked := filepath.Join(root, "workspaces", ".retired-review_attempt_"+strings.Repeat("1", 32), "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(dir, "git")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
case "$*" in
  *"init --bare"*) for cache do :; done; mkdir -p "$cache/objects/pack" ;;
  *"rev-parse --is-bare-repository"*) echo true ;;
  *" repack "*) : > %s ;;
  *) exit 91 ;;
esac
`, fixtureShellQuote(marker))
	if err := os.WriteFile(git, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	m, err := New(root, git)
	if err != nil {
		t.Fatal(err)
	}
	cache, err := m.CachePath(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	m.fetchGate <- struct{}{}
	initErr := m.initializeCache(t.Context(), 1, cache)
	<-m.fetchGate
	if initErr != nil {
		t.Fatal(initErr)
	}
	for i := range cacheMaintenancePacks + 1 {
		if err := os.WriteFile(filepath.Join(packs, fmt.Sprintf("%d.pack", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(locked, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var reported error
	done, err := m.StartPruning(ctx, func(context.Context, string) (bool, error) { return true, nil }, func(err error) {
		reported = err
		cancel()
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop")
	}
	if !errors.Is(reported, os.ErrPermission) {
		t.Fatal("the stuck checkout was not reported", reported)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("a stuck checkout stopped the cache repack", err)
	}
}

// A full sweep's worth of refused checkouts must not hold back the rest for ever,
// and must be tried again once the others have had their turn.
func TestPruneReachesCheckoutsBehindASweepOfRefusals(t *testing.T) {
	root := filepath.Join(t.TempDir(), "isolated")
	workspaces := filepath.Join(root, "workspaces")
	for _, path := range []string{root, filepath.Join(root, "repositories"), workspaces} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 20 {
		if err := os.Mkdir(filepath.Join(workspaces, fmt.Sprintf("review_attempt_%032x", i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	m := fixturePruneManager(t, root)
	refused, blocked := map[string]bool{}, true
	sweep := func() (int, error) {
		return m.pruneWithRename(t.Context(), func(context.Context, string) (bool, error) { return true, nil }, func(r *os.Root, name, target string) error {
			if blocked && (len(refused) < 16 || refused[name]) {
				refused[name] = true
				return &os.LinkError{Op: "rename", Old: name, New: target, Err: os.ErrPermission}
			}
			return r.Rename(name, target)
		})
	}
	if n, err := sweep(); n != 0 || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("first sweep removed=%d err=%v", n, err)
	}
	if n, err := sweep(); n != 4 || err != nil {
		t.Fatalf("checkouts behind sixteen refusals: removed=%d err=%v", n, err)
	}
	blocked = false
	if n, err := sweep(); n != 16 || err != nil {
		t.Fatalf("released checkouts: removed=%d err=%v", n, err)
	}
}

func TestLocalCheckoutRefusalDistinguishesSharingViolations(t *testing.T) {
	sharing := &os.PathError{Op: "remove", Path: "fixture", Err: syscall.Errno(32)}
	for _, tc := range []struct {
		platform string
		err      error
		want     bool
	}{
		{"windows", sharing, true},
		{"linux", sharing, false},
		{"windows", os.ErrPermission, true},
		{"linux", os.ErrPermission, true},
		{"windows", errVerification, false},
		{"windows", errors.New("synthetic storage failure"), false},
	} {
		if got := localCheckoutRefusal(tc.platform, tc.err); got != tc.want {
			t.Fatalf("platform %s, error %v: local=%t want %t", tc.platform, tc.err, got, tc.want)
		}
	}
}
