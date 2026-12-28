//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

func TestHelperVerificationDoesNotCreateStateOrContactService(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "not-created")
	t.Setenv("XDG_STATE_HOME", state)
	if err := verifyHostConfiguration("", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatal("verification created wake state", err)
	}
	profiles := filepath.Join(root, "profiles.json")
	// A valid local binding deliberately names an absent credential and an
	// unreachable server. Verification must do neither network nor credential IO.
	if err := os.WriteFile(profiles, []byte(`{"version":1,"profiles":{"manager":{"server_url":"https://example.invalid","instance_id":"instance-x","project_id":"project-x","worker_id":"worker-x","credential_file":"missing-secret"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyHostConfiguration(profiles, "manager"); err != nil {
		t.Fatal("valid local profile rejected", err)
	}
	if err := verifyHostConfiguration(profiles, "missing"); err == nil {
		t.Fatal("unknown profile accepted")
	}
	if err := verifyHostConfiguration(profiles, ""); err == nil {
		t.Fatal("incomplete profile selection accepted")
	}
	if err := os.WriteFile(state, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyHostConfiguration("", ""); err == nil {
		t.Fatal("unsafe state path accepted")
	}
}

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
	held := true
	defer func() {
		if held {
			activity.RUnlock()
		}
	}()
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
	held = false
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
	u := &selfUpdate{managed: true, executable: path, started: started, revision: "trial", trialID: "fixture-trial", look: time.Millisecond,
		confirm: func(_ context.Context, revision, trialID string) error {
			calls++
			attempts <- revision + "/" + trialID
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
			if revision != u.revision+"/"+u.trialID {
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

func TestHelperDoesNotExecAfterCanceledConfirmation(t *testing.T) {
	previous := reached.Swap(true)
	t.Cleanup(func() { reached.Store(previous) })
	path := filepath.Join(t.TempDir(), "fc-wake")
	if err := os.WriteFile(path, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	confirmed, executed := false, false
	u := &selfUpdate{managed: true, executable: path, trialID: "fixture-trial", look: time.Millisecond, settle: -time.Second,
		confirm: func(context.Context, string, string) error {
			confirmed = true
			cancel()
			return nil
		},
		execute: func(string, []string, []string) error {
			executed = true
			return os.ErrPermission
		}}
	u.run(ctx)
	if !confirmed || executed {
		t.Fatalf("confirmed=%v executed=%v", confirmed, executed)
	}
	if !activity.TryLock() {
		t.Fatal("canceled update held the activity lock")
	}
	activity.Unlock()
}

func TestHelperRetriesTemporaryExecButNotPermanentFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fc-wake")
	if err := os.WriteFile(path, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	execErr := error(syscall.ENOMEM)
	u := &selfUpdate{executable: path, execute: func(string, []string, []string) error { return execErr }}
	t.Cleanup(u.closeAttempted)
	u.replace()
	first := u.attempted
	if first == nil || u.retryAt.IsZero() || u.replaced() {
		t.Fatal("temporary failure did not pin the file and delay its retry")
	}
	u.retryAt = time.Now().Add(-time.Second)
	if !u.replaced() {
		t.Fatal("temporary failure did not become retryable")
	}
	execErr = os.ErrPermission
	u.replace()
	if _, err := first.Stat(); err == nil || u.attempted == nil || !u.retryAt.IsZero() || u.replaced() {
		t.Fatal("permanent failure did not suppress the same file or close the previous descriptor")
	}
	for _, temporary := range []syscall.Errno{syscall.EAGAIN, syscall.EMFILE, syscall.ENFILE} {
		execErr = temporary
		u.replace()
		if u.retryAt.IsZero() || u.replaced() {
			t.Fatalf("temporary %v failure should delay its retry", temporary)
		}
		u.retryAt = time.Now().Add(-time.Second)
		if !u.replaced() {
			t.Fatalf("same file did not become retryable after %v", temporary)
		}
		// A retry re-pins the same installed inode and re-arms the bounded delay.
		prior := u.attempted
		u.replace()
		if _, err := prior.Stat(); err == nil || u.attempted == nil || u.retryAt.IsZero() || u.replaced() {
			t.Fatalf("retry after %v did not re-pin the file and delay", temporary)
		}
	}
	if err := os.WriteFile(path+".new", []byte("newer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	if !u.replaced() {
		t.Fatal("a different installed replacement was delayed by the previous transient failure")
	}
}

func TestHelperStartAndConfirmWaitCancelWhileTransitionLocked(t *testing.T) {
	previous := reached.Swap(true)
	t.Cleanup(func() { reached.Store(previous) })
	for _, confirm := range []bool{false, true} {
		name := "start"
		if confirm {
			name = "confirm"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "wake", "fc-wake")
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("fixture"), 0o755); err != nil {
				t.Fatal(err)
			}
			lock, err := os.OpenFile(filepath.Join(root, ".helper.lock"), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				installation := clientupdate.Installation{Root: root}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				entered := make(chan struct{}, 1)
				executed := false
				u := &selfUpdate{installation: installation, managed: true, executable: path,
					look: time.Millisecond, settle: -time.Second, revision: "trial", trialID: "fixture-trial",
					confirm: func(ctx context.Context, revision, trialID string) error {
						entered <- struct{}{}
						return installation.ConfirmHelper(ctx, revision, trialID)
					},
					execute: func(string, []string, []string) error {
						executed = true
						return os.ErrPermission
					}}
				go func() {
					defer close(done)
					if confirm {
						u.run(ctx)
					} else {
						u.start(ctx, wakeHelperKey("instance", "project", "host"))
					}
				}()
				if confirm {
					select {
					case <-entered:
					case <-time.After(time.Second):
						t.Fatal("confirmation did not start")
					}
				}
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("transition did not wait for held helper lock")
				default:
				}
				cancel()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatal("canceled helper transition waited for lock")
				}
				if executed {
					t.Fatal("helper executed after cancellation")
				}
			})
		})
	}
}
