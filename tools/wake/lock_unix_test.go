//go:build unix

package main

import (
	"path/filepath"
	"testing"
)

func TestWakeStateLockCanBeReacquiredAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wake.lock")
	for range 2 {
		release, err := lockState(path)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
}
