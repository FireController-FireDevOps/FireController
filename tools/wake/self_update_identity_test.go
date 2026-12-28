//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRunningHelperIdentityDoesNotCreditReplacementAtStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fc-wake")
	if err := os.WriteFile(path, []byte("replacement"), 0o755); err != nil {
		t.Fatal(err)
	}
	installed, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	started, err := runningHelperFile(path, "different-revision")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		if actual, err := os.Stat("/proc/self/exe"); err == nil &&
			(started == nil || !os.SameFile(actual, started) || os.SameFile(installed, started)) {
			t.Fatal("did not identify the currently running inode")
		}
	}
	u := &selfUpdate{executable: path, started: started, execute: func(string, []string, []string) error { return os.ErrPermission }}
	if !u.replaced() {
		t.Fatal("missed replacement installed during startup")
	}
	u.replace()
	if u.replaced() || !os.SameFile(u.started, installed) {
		t.Fatal("failed exec did not retain attempted replacement")
	}
}

func TestInstalledHelperRevisionFallbackDoesNotCreditUnknownOrDifferentImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fc-wake")
	if err := os.WriteFile(path, []byte("not the running binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	started, err := installedHelperBaseline(path, "running-revision")
	if err != nil || started != nil {
		t.Fatal("different image received a running baseline", started, err)
	}
	u := &selfUpdate{executable: path, started: started}
	if !u.replaced() {
		t.Fatal("unknown baseline suppressed a fresh replacement attempt")
	}
}

func TestWakeTrialKeysFollowStableLocalConsumer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fc-wake")
	key := wakeHelperKey(path, "fixture-host")
	if key != wakeHelperKey(path, "FIXTURE-HOST") || key != wakeHelperKey(filepath.Join(path, "."), "fixture-host") || len(key) != 64 {
		t.Fatal("stable consumer key changed")
	}
	if key == wakeHelperKey(path, "other-host") || key == wakeHelperKey(path+"-other", "fixture-host") {
		t.Fatal("different stable helper consumer shared a trial key")
	}
}
