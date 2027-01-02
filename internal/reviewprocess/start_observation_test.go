package reviewprocess

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunReportsSuccessfulSpawnBeforeWaiting(t *testing.T) {
	if !processGroupsSupported {
		t.Skip("owned process groups are unavailable on this platform")
	}
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("shell unavailable")
	}
	r := &Runner{executable: shell, now: time.Now}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan time.Time, 1)
	finished := make(chan runResult, 1)
	go func() {
		finished <- r.run(ctx, t.TempDir(), []string{"-c", "exec sleep 30"}, 1024, 1024, func(at time.Time) { started <- at })
	}()
	var at time.Time
	select {
	case at = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("spawn callback missing while running")
	}
	select {
	case <-finished:
		t.Fatal("process returned before callback could be observed")
	default:
	}
	cancel()
	if err := checkCanceledSpawn(at, ctx.Err(), finished, time.After(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	r.executable = "/nonexistent/firecontroller-test-executable"
	called := false
	failed := r.run(t.Context(), t.TempDir(), nil, 1024, 1024, func(time.Time) { called = true })
	if called || failed.capture.Started {
		t.Fatal("failed spawn invented start")
	}
}

func TestRunReapsChildBeforePropagatingStartCallbackPanic(t *testing.T) {
	requireIsolatedHomeTestPlatform(t)
	if !processGroupsSupported {
		t.Skip("owned process groups are unavailable on this platform")
	}
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("shell unavailable")
	}
	homeRoot := t.TempDir()
	r := &Runner{executable: shell, now: time.Now, home: t.TempDir(), homeRoot: homeRoot}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sentinel := &struct{ message string }{"synthetic start callback panic"}
	dir, pid := t.TempDir(), 0
	func() {
		defer func() {
			if got := recover(); got != sentinel {
				t.Fatalf("callback panic did not propagate unchanged: %v", got)
			}
		}()
		r.run(ctx, dir, []string{"-c", `printf '%s\n' "$$" > child.pid; exec sleep 30`}, 1024, 1024, func(time.Time) {
			for ctx.Err() == nil && pid == 0 {
				if raw, err := os.ReadFile(filepath.Join(dir, "child.pid")); err == nil && strings.HasSuffix(string(raw), "\n") {
					pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
				}
				time.Sleep(time.Millisecond)
			}
			panic(sentinel)
		})
	}()
	if pid <= 0 {
		t.Fatal("child did not report its PID before the panic")
	}
	child, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Release()
	// An unreaped child still answers, so this proves it was waited for too.
	if err := child.Signal(syscall.Signal(0)); !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
		_ = child.Kill()
		t.Fatalf("child outlived the panic: %v", err)
	}
	entries, err := os.ReadDir(homeRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("panic skipped owned-process reaping/home release: %v (%d homes)", err, len(entries))
	}
}

// This test-only assertion keeps the existing observation bounded and requires
// the cancellation result as well as the original start evidence.
func checkCanceledSpawn(at time.Time, ctxErr error, finished <-chan runResult, timeout <-chan time.Time) error {
	select {
	case result := <-finished:
		if at.IsZero() || !result.capture.Started || !result.capture.Exited || ctxErr != context.Canceled || result.err == nil || result.capture.ExitCode != -1 {
			return errors.New("spawn fixture did not retain the canceled execution result")
		}
		return nil
	case <-timeout:
		return errors.New("spawn fixture did not finish after cancellation")
	}
}

func TestCanceledSpawnObservationWithFakeCompletion(t *testing.T) {
	at := time.Unix(1, 0)
	expected := runResult{capture: Capture{Started: true, Exited: true, ExitCode: -1}, err: context.Canceled}
	for _, tc := range []struct {
		name     string
		result   runResult
		terminal bool
		ctxErr   error
		wantOK   bool
	}{
		{"canceled", expected, true, context.Canceled, true},
		{"ordinary completion", runResult{capture: Capture{Started: true, Exited: true}}, true, context.Canceled, false},
		{"cleanup unconfirmed", runResult{capture: Capture{Started: true, ExitCode: -1}, err: context.Canceled}, true, context.Canceled, false},
		{"context not canceled", expected, true, nil, false},
		{"no result before bound", runResult{}, false, context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finished := make(chan runResult, 1)
			timeout := make(chan time.Time, 1)
			if tc.terminal {
				finished <- tc.result
			} else {
				timeout <- at.Add(5 * time.Second)
			}
			if got := checkCanceledSpawn(at, tc.ctxErr, finished, timeout); (got == nil) != tc.wantOK {
				t.Fatalf("checkCanceledSpawn() = %v, want success=%v", got, tc.wantOK)
			}
		})
	}
}
