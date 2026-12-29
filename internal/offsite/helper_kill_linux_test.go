package offsite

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

	"golang.org/x/sys/unix"
)

// blockingRclone configures an rclone that reports its PID and never finishes.
func blockingRclone(t *testing.T, c Config) (started string) {
	t.Helper()
	started = filepath.Join(t.TempDir(), "started")
	script := "#!/bin/sh\necho $$ > '" + started + ".tmp' && mv '" + started + ".tmp' '" + started + "'\nexec sleep 60\n"
	if err := os.WriteFile(c.RcloneBinary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.RcloneConfig, []byte("private fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	return started
}

func rclonePID(t *testing.T, started string) int {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if b, err := os.ReadFile(started); err == nil {
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
	}
	t.Fatal("transfer never started")
	return 0
}

func TestOffsiteDestinationStaysBusyUntilRcloneExits(t *testing.T) {
	f := newFixture(t)
	started := blockingRclone(t, f.c)
	s, err := openSession(f.c, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.transport.get(t.Context(), "cloud:fixture/archive", filepath.Join(s.work, "archive"))
	}()
	pid := rclonePID(t, started)
	// What a hard kill does to the helper's own descriptor. Close would race
	// with the command that was handed this file.
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if err := syscall.Dup3(int(null.Fd()), int(s.lockFile.Fd()), syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	_, err = lockSession(f.c)
	wantCode(t, err, "offsite_busy")
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-done
	next, err := lockSession(f.c)
	if err != nil {
		t.Fatal("destination stayed busy after rclone exited", err)
	}
	next.close()
}

func TestOffsiteHardKilledHelperStopsRclone(t *testing.T) {
	const helper = "FC_TEST_OFFSITE_KILL_HELPER"
	if state := os.Getenv(helper); state != "" {
		c := Config{StateDir: state, RcloneBinary: os.Getenv(helper + "_BINARY"), RcloneConfig: os.Getenv(helper + "_CONFIG"), MaxBundleBytes: 1 << 20}
		s, err := lockSession(c)
		if err != nil {
			t.Fatal(err)
		}
		(&rclone{c: c, work: state, custody: s.lockFile}).run(t.Context(), "version")
		return
	}
	f := newFixture(t)
	started := blockingRclone(t, f.c)
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), helper+"="+f.c.StateDir, helper+"_BINARY="+f.c.RcloneBinary, helper+"_CONFIG="+f.c.RcloneConfig)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Register cleanup before waiting for the descendant PID: even a timeout
	// or malformed start marker must not leave the helper running or unreaped.
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	pid := rclonePID(t, started)
	// A pidfd identifies this exact descendant even if its numerical PID is
	// later reused, and becomes readable when it exits even before reaping.
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("cannot observe synthetic rclone PID %d: %v", pid, err)
	}
	t.Cleanup(func() {
		// A regression of parent-death handling must not leave the known
		// synthetic transfer alive. The pidfd cannot target a reused PID.
		_ = unix.PidfdSendSignal(pidfd, unix.SIGKILL, nil, 0)
		_ = unix.Close(pidfd)
	})
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	// Check actual process exit independently of the inherited lease. A process
	// that closed its descriptor but continued running must still fail this test.
	for deadline := time.Now().Add(10 * time.Second); ; {
		poll := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
		n, err := unix.Poll(poll, 10)
		if err != nil && err != unix.EINTR {
			t.Fatalf("cannot poll synthetic rclone PID %d: %v", pid, err)
		}
		if n > 0 {
			if poll[0].Revents&(unix.POLLIN|unix.POLLHUP) == 0 {
				t.Fatalf("unexpected pidfd poll events for rclone PID %d: %d", pid, poll[0].Revents)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("synthetic rclone PID %d outlived its hard-killed helper", pid)
		}
	}
	// rclone would hold the inherited lease for a minute if it outlived the helper.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		s, err := lockSession(f.c)
		if err == nil {
			s.close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("rclone outlived its hard-killed helper", err)
		}
	}
}

func TestOffsiteCancellationRequiresMatchingSignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		t.Run(sig.String(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-c", "echo ready; exec sleep 5")
			// Trigger cancellation only once the child has started.
			cmd.Stdout = &boundedOutput{stop: cancel}
			processGroup(cmd)
			if sig != syscall.SIGKILL {
				// Model a successful callback but an independent signal winning the race.
				cmd.Cancel = func() error { return cmd.Process.Signal(sig) }
			}
			err := runOffsiteChild(ctx, cmd)
			if sig == syscall.SIGKILL {
				wantCode(t, err, "offsite_cancelled")
				return
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != sig {
				t.Fatalf("lost independent signal %v: %v", sig, err)
			}
		})
	}
}
