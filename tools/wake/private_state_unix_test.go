//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreparePrivateWakeDirectoryReopensOwnedState(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(parent, "nested", "state")
	want := filepath.Join(base, "fc-wake")
	for range 2 {
		got, err := preparePrivateWakeDirectory(base)
		if err != nil || got != want {
			t.Fatalf("directory = %q, %v; want %q", got, err, want)
		}
		info, err := os.Stat(got)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0700 {
			t.Fatalf("mode = %o", got)
		}
	}
}
