//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

func TestHelperMovesOnlyWhenNothingIsInHand(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "wake", "fc-wake")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	started, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	moved := make(chan string, 4)
	u := &selfUpdate{installation: clientupdate.Installation{Root: root}, managed: true, executable: path, started: started, look: time.Millisecond, settle: time.Hour,
		execute: func(program string, _, _ []string) error { moved <- program; return os.ErrPermission }}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	defer func() { cancel(); <-done }()

	activity.RLock() // a wake is being delivered
	go func() {
		defer close(done)
		u.run(ctx)
	}()
	if err := os.WriteFile(path+".new", []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	select {
	case <-moved:
		t.Fatal("moved during a wake")
	case <-time.After(200 * time.Millisecond):
	}
	activity.RUnlock()
	select {
	case program := <-moved:
		if program != path {
			t.Fatal(program)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("never moved")
	}
	// The new file could not start: wakes go on, without trying it again.
	select {
	case <-moved:
		t.Fatal("tried the same file again")
	case <-time.After(200 * time.Millisecond):
	}
	if !activity.TryLock() {
		t.Fatal("wakes stayed held")
	}
	activity.Unlock()
}

func TestHelperRetriesFailedConfirmation(t *testing.T) {
	previous := reached.Swap(true)
	t.Cleanup(func() { reached.Store(previous) })
	root := t.TempDir()
	path := filepath.Join(root, "fc-wake")
	if err := os.WriteFile(path, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	started, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	attempts := make(chan string, 8)
	calls := 0
	u := &selfUpdate{managed: true, executable: path, started: started, revision: "trial", look: time.Millisecond,
		confirm: func(revision string) error {
			calls++
			attempts <- revision
			if calls == 1 {
				return os.ErrPermission
			}
			return nil
		}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		u.run(ctx)
	}()
	defer func() { cancel(); <-done }()
	for attempt := 0; attempt < 2; attempt++ {
		select {
		case revision := <-attempts:
			if revision != u.revision {
				t.Fatal(revision)
			}
		case <-time.After(time.Second):
			t.Fatal("did not retry confirmation")
		}
	}
	select {
	case <-attempts:
		t.Fatal("confirmed a settled trial again")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestHelperFailedExecKeepsOnlyAttemptedFileIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fc-wake")
	install := func(name string) {
		t.Helper()
		if err := os.WriteFile(path+".new", []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	install("A")
	started, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	install("B")
	attemptedB, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	u := &selfUpdate{executable: path, started: started, execute: func(string, []string, []string) error {
		install("C") // A later file arrives while Exec of B fails.
		return os.ErrPermission
	}}
	t.Cleanup(u.closeAttempted)
	u.replace()
	if !os.SameFile(u.started, attemptedB) || !u.replaced() {
		t.Fatal("failed exec of B hid replacement C")
	}
	fileB := u.attempted
	if fileB == nil {
		t.Fatal("failed exec of B did not pin its inode")
	}
	if info, err := fileB.Stat(); err != nil || !os.SameFile(info, attemptedB) {
		t.Fatalf("B inode not held after replacement: %v", err)
	}
	attemptedC, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	u.execute = func(string, []string, []string) error {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return os.ErrPermission
	}
	u.replace()
	fileC := u.attempted
	if fileC == nil || fileC == fileB {
		t.Fatal("failed exec of C did not replace the pinned inode")
	}
	if _, err := fileB.Stat(); err == nil {
		t.Fatal("previous attempted descriptor stayed open")
	}
	if info, err := fileC.Stat(); err != nil || !os.SameFile(info, attemptedC) {
		t.Fatalf("C inode not held after unlink: %v", err)
	}
	u.replace() // An open failure must not discard the valid C identity.
	if u.started == nil || !os.SameFile(u.started, attemptedC) || u.attempted != fileC {
		t.Fatal("missing executable discarded last attempted identity")
	}
	install("D")
	if !u.replaced() {
		t.Fatal("replacement after missing executable was not noticed")
	}
	u.run(t.Context()) // unmanaged here: exercise return cleanup without a watcher
	if _, err := fileC.Stat(); err == nil || u.attempted != nil {
		t.Fatal("last attempted descriptor stayed open after run returned")
	}
}
