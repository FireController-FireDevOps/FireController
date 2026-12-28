//go:build !windows

package main

import (
	"context"
	"errors"
	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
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
	running, started, err := helperFileIdentity(clientupdate.RunningHelperIdentity, func() (os.FileInfo, error) { return installedHelperBaseline(path, "different-revision") })
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		if actual, err := os.Stat("/proc/self/exe"); err == nil &&
			(running == nil || !os.SameFile(actual, running) || !os.SameFile(actual, started) || os.SameFile(installed, started)) {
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

func TestSelfUpdateRequiresExecutablePathDiscovery(t *testing.T) {
	// A valid-looking managed helper path is not sufficient when the
	// platform could not identify the process executable.
	path := filepath.Join(t.TempDir(), "wake", "fc-wake")
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("candidate"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{"", path} {
		u := selfUpdateFromExecutable(candidate, os.ErrNotExist)
		if u.managed || u.executable != "" || u.installation.Root != "" || u.running != nil || u.started != nil {
			t.Fatalf("failed path discovery enabled or inferred managed state: %+v", u)
		}
		if err := u.startTrial(t.Context(), "key", func(context.Context, string, string, os.FileInfo) (bool, string, error) {
			t.Fatal("unidentified helper started a managed trial")
			return false, "", nil
		}); err != nil {
			t.Fatal(err)
		}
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

func TestWakeTrialKeysFollowStableProjectConsumer(t *testing.T) {
	host := "fixture-host"
	key := wakeHelperKey("instance", "project", host)
	for _, other := range []string{
		wakeHelperKey("other-instance", "project", host),
		wakeHelperKey("instance", "other-project", host),
		wakeHelperKey("instance", "project", "other-host"),
		unboundWakeHelperKey("profiles.json", "project", host),
	} {
		if key == other {
			t.Fatal("different stable helpers shared a trial key")
		}
	}
	if key != wakeHelperKey("instance", "project", host) || len(key) != 64 {
		t.Fatal("stable consumer key changed")
	}
}

func TestObservedSameRevisionInodeCannotCreditRunningTrial(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fc-wake")
	if err := os.WriteFile(path, []byte("same revision replacement"), 0700); err != nil {
		t.Fatal(err)
	}
	installed, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	running, observed, err := helperFileIdentity(func() (os.FileInfo, error) { return nil, errors.New("kernel proof unavailable") }, func() (os.FileInfo, error) { return installed, nil })
	if err != nil || running != nil || !os.SameFile(installed, observed) {
		t.Fatalf("observation falsely credited running identity: %v %v %v", running, observed, err)
	}
	u := &selfUpdate{managed: true, executable: path, revision: "same-revision", running: running, started: observed}
	if u.replaced() {
		t.Fatal("observed same file would cause an endless re-exec")
	}
	called := false
	if err := u.startTrial(t.Context(), "key", func(_ context.Context, _ string, _ string, identity os.FileInfo) (bool, string, error) {
		called = true
		if identity != nil {
			t.Fatal("observed replacement passed to actual trial start")
		}
		return false, "", nil
	}); err != nil || !called || u.trialID != "" {
		t.Fatalf("unproven startup received trial receipt: %v", err)
	}
}
