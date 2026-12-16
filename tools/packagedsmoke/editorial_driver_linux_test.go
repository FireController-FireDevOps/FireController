//go:build packaged_smoke && linux

package packagedsmoke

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

const (
	editorialDriverMode  = "FC_PACKAGED_EDITORIAL_DRIVER"
	editorialTimeoutExit = 124
	editorialCleanupExit = 125
	editorialReapLimit   = 2 * time.Second
)

func editorialDriverCommand(ctx context.Context, env []string, node, script, config string) (*exec.Cmd, context.CancelFunc, error) {
	if !editorialChildInventoryAvailable() {
		return nil, nil, errors.New("kernel does not expose an owned child inventory")
	}
	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, nil, errors.New("editorial supervisor requires a deadline")
	}
	// The supervisor, unlike the browser workload, must finish its cleanup
	// after the workload deadline. Give it both bounded join windows first.
	safety, cancel := context.WithDeadline(context.Background(), deadline.Add(stepTimeout+2*editorialReapLimit+2*time.Second))
	command := exec.CommandContext(safety, self, "-test.run=^TestEditorialDriverSupervisor$")
	command.Env = append(append([]string{}, env...),
		editorialDriverMode+"=1", "FC_EDITORIAL_NODE="+node,
		"FC_EDITORIAL_SCRIPT="+script, "FC_EDITORIAL_CONFIG="+config,
		"FC_EDITORIAL_DEADLINE="+strconv.FormatInt(deadline.UnixNano(), 10))
	command.WaitDelay = time.Second
	return command, cancel, nil
}

func TestEditorialDriverSupervisor(t *testing.T) {
	if os.Getenv(editorialDriverMode) != "1" {
		return
	}
	// This is a dedicated process containing no unrelated commands. Observe
	// only children belonging to it, including detached browser descendants
	// reparented to it when Node exits. Do not use recorded PIDs or PGIDs.
	if !editorialChildInventoryAvailable() || unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) != nil {
		os.Exit(editorialCleanupExit)
	}
	nanos, err := strconv.ParseInt(os.Getenv("FC_EDITORIAL_DEADLINE"), 10, 64)
	if err != nil {
		os.Exit(editorialCleanupExit)
	}
	remaining := time.Until(time.Unix(0, nanos))
	if remaining <= 0 {
		os.Exit(editorialTimeoutExit)
	}
	child := exec.Command(os.Getenv("FC_EDITORIAL_NODE"), os.Getenv("FC_EDITORIAL_SCRIPT"), os.Getenv("FC_EDITORIAL_CONFIG"))
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if child.Start() != nil {
		os.Exit(editorialCleanupExit)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	timer := time.NewTimer(remaining)
	timedOut := false
	select {
	case err = <-done:
	case <-timer.C:
		timedOut = true
		_ = child.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(stepTimeout):
			_ = child.Process.Kill()
			select {
			case <-done:
			case <-time.After(editorialReapLimit):
				os.Exit(editorialCleanupExit)
			}
		}
	}
	timer.Stop()
	// The driver is already joined. No other goroutine reaps adopted
	// children, so an observed child can become a zombie, but its PID
	// cannot be reused before this supervisor performs the exact wait.
	if !reapEditorialDescendants(time.Now().Add(editorialReapLimit)) {
		os.Exit(editorialCleanupExit)
	}
	if timedOut {
		os.Exit(editorialTimeoutExit)
	}
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func editorialChildInventoryAvailable() bool {
	// The supervisor cannot safely fall back to searching the host process
	// table. Refuse this harness before launching Node on unsupported kernels.
	_, err := os.ReadFile("/proc/self/task/" + strconv.Itoa(os.Getpid()) + "/children")
	return err == nil
}

func reapEditorialDescendants(deadline time.Time) bool {
	for time.Now().Before(deadline) {
		pid, err := unix.Wait4(-1, nil, unix.WNOHANG, nil)
		if errors.Is(err, unix.ECHILD) {
			return true
		}
		if errors.Is(err, unix.EINTR) || pid > 0 {
			continue
		}
		if err != nil {
			return false
		}
		paths, err := filepath.Glob("/proc/self/task/*/children")
		if err != nil || len(paths) == 0 {
			return false
		}
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if errors.Is(err, os.ErrNotExist) {
				continue // a runtime thread exited; rescan during the next pass
			}
			if err != nil {
				return false
			}
			for _, value := range strings.Fields(string(raw)) {
				pid, err := strconv.Atoi(value)
				if err != nil || pid <= 1 {
					return false
				}
				if err := unix.Kill(pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
					return false
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func TestEditorialDriverJoinsDetachedOwnedChild(t *testing.T) {
	if !editorialChildInventoryAvailable() {
		t.Skip("node child inventory is unavailable on this Linux kernel")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node required for packaged driver ownership regression")
	}
	script := filepath.Join(t.TempDir(), "detached.mjs")
	if err := os.WriteFile(script, []byte(`import { spawn } from 'node:child_process';
const child = spawn(process.execPath, ['-e', 'setTimeout(() => {}, 20000)'],
                    { detached:true, stdio:'ignore' });
child.on('spawn', () => console.log('owned child started'));
child.unref();
`), 0600); err != nil {
		t.Fatal("could not write owned fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), stepTimeout)
	defer cancel()
	command, finish, err := editorialDriverCommand(ctx, nil, node, script, "")
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	output, err := command.CombinedOutput()
	if err != nil || string(output) != "owned child started\n" {
		t.Fatalf("owned detached child did not join: %v", err)
	}
}
