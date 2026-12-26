//go:build linux || darwin

package clientupdate

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestSameRevisionInstallRepairsOnlyDamagedRelease(t *testing.T) {
	root := t.TempDir()
	f := &fixture{t: t, Installation: Installation{Root: filepath.Join(root, "clients"), Home: filepath.Join(root, "home")}}
	release := newRelease(revisionA)
	bundle := f.local(release)
	if result, err := f.Install(t.Context(), bundle, true); err != nil || result.State != "updated" {
		t.Fatal(result, err)
	}
	path := filepath.Join(f.Root, revisionA, "bin", "fc")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := f.Install(t.Context(), bundle, false); err != nil || result.State != "unchanged" {
		t.Fatal("valid selected release was not left alone", result, err)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Fatal("valid same-revision install replaced an existing program", err)
	}

	if err := os.WriteFile(path, []byte("damaged"), 0o755); err != nil {
		t.Fatal(err)
	}
	bad := bundle
	bad.SHA256 = digest([]byte("not this archive"))
	if result, err := f.Install(t.Context(), bad, false); err == nil || result.State != "" {
		t.Fatal("damaged selected release falsely reported unchanged", result, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "damaged" || f.Current() != revisionA {
		t.Fatal("failed repair altered the selected target", string(got), err)
	}

	if result, err := f.Install(t.Context(), bundle, false); err != nil || result.State != "updated" || result.PreviousRevision != revisionA {
		t.Fatal("same-revision repair failed", result, err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, []byte(release.programs["fc"])) {
		t.Fatal("same-revision repair did not restore verified bytes", err)
	}
	if f.Current() != revisionA || verifyRelease(filepath.Join(f.Root, revisionA), revisionA) != nil {
		t.Fatal("repair lost the selected release")
	}
	if staged, _ := filepath.Glob(filepath.Join(f.Root, stagedPrefix+"*")); len(staged) != 0 {
		t.Fatal("repair left staging directories", staged)
	}
}

func TestPublishReleaseExchangePreservesSelectedPathAcrossCleanup(t *testing.T) {
	i := Installation{Root: t.TempDir()}
	staged := filepath.Join(i.Root, stagedPrefix+"test")
	source, target := filepath.Join(staged, "release"), filepath.Join(i.Root, revisionA)
	if err := writeFile(filepath.Join(source, "bin", "fc"), []byte("verified replacement"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(target, "bin", "fc"), []byte("existing release"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := i.selectRelease(revisionA); err != nil {
		t.Fatal(err)
	}

	// A failed exchange must not rename or remove the old target first.
	if err := publishRelease(filepath.Join(staged, "missing"), target); err == nil {
		t.Fatal("missing staged source unexpectedly replaced release")
	}
	if got, err := os.ReadFile(filepath.Join(i.current(), "bin", "fc")); err != nil || string(got) != "existing release" {
		t.Fatal("failed exchange lost selected target", string(got), err)
	}
	if err := publishRelease(source, target); err != nil {
		t.Fatal("atomic exchange on supported test filesystem failed", err)
	}
	if got, err := os.ReadFile(filepath.Join(source, "bin", "fc")); err != nil || string(got) != "existing release" {
		t.Fatal("exchange did not move displaced bytes into staging", string(got), err)
	}

	// Simulate restart after publication but before the updater's ordinary
	// deferred cleanup. It may remove staging, never the selected target.
	i.removeStaged()
	if got, err := os.ReadFile(filepath.Join(i.current(), "bin", "fc")); err != nil || string(got) != "verified replacement" {
		t.Fatal("restart cleanup lost repaired selected target", string(got), err)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Fatal("staging cleanup failed", err)
	}
}
