//go:build unix

package main

import (
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestWakeStateLockCanBeReacquiredAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wake.lock")
	release, err := lockState(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if second, err := lockState(path); err == nil {
		second()
		t.Fatal("a second helper acquired the held lock")
	} else if !errors.Is(err, syscall.EWOULDBLOCK) || !strings.Contains(err.Error(), "another helper owns") {
		t.Fatalf("lock contention: %v", err)
	}
	release()
	reacquired, err := lockState(path)
	if err != nil {
		t.Fatal(err)
	}
	reacquired()
}
