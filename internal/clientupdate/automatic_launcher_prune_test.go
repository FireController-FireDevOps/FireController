//go:build !windows

package clientupdate

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAutomaticUpdateRetainsUnknownCustomLauncherTargets(t *testing.T) {
	f := setup(t)
	// A deployment may have declared additional roots through an independently
	// supplied settings file. The automatic updater cannot know this root or
	// its custom launcher filename from its followed profile.
	custom := filepath.Join(f.Home, "bin")
	if err := os.MkdirAll(custom, 0755); err != nil {
		t.Fatal(err)
	}
	oldest := fmt.Sprintf("%040d", 1)
	for n := range keepReleases + 1 {
		revision := fmt.Sprintf("%040d", n+1)
		path := filepath.Join(f.Root, revision)
		if err := writeFile(filepath.Join(path, "bin", "fc"), []byte("fixture"), 0755); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(int64(n+1), 0)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(f.Root, oldest, "bin", "fc")
	wrapper := filepath.Join(custom, "my-controller")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec "+target+" \"$@\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	f.publish(newRelease(revisionB))
	if result, err := f.checkNow(); err != nil || result.State != "updated" || f.Current() != revisionB {
		t.Fatal("automatic update did not select offered release", result, err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatal("automatic update deleted the custom pinned launcher target", err)
	}
	// Manual completion remains the explicit path: after the custom launcher
	// has been migrated, the owner can prune normally.
	if err := os.Remove(wrapper); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Prune(t.Context(), revisionB); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("explicit pruning no longer removed the unreferenced old release", err)
	}
}
