//go:build unix

package reviewworkspace

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Git's HTTPS and index-pack descendants belong to this one command group.
// Cancellation and final cleanup must not leave them writing after its gate
// has been released. This mirrors the native review process ownership rule.
func configureFetchProcess(command *exec.Cmd) func() {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill := func() error {
		if command.Process == nil || command.Process.Pid <= 0 {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	command.Cancel = kill
	return func() { _ = kill() }
}

const fetchGroupExitGrace = 100 * time.Millisecond
const fetchGroupProbeInterval = 5 * time.Millisecond

// Match the established reviewprocess absence contract. A successful
// termination request is not confirmation; only an observed absence is.
func confirmFetchProcessAbsent(command *exec.Cmd) bool {
	if command.Process == nil || command.Process.Pid <= 0 {
		return false
	}
	absent, err := waitFetchGroupAbsent(command.Process.Pid, syscall.Kill, time.Now, time.Sleep)
	return absent && err == nil
}

func fetchGroupAbsent(pid int, signal func(int, syscall.Signal) error) (bool, error) {
	if pid <= 0 {
		return false, os.ErrInvalid
	}
	err := signal(-pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return true, nil
	}
	return false, err
}

func waitFetchGroupAbsent(pid int, signal func(int, syscall.Signal) error, now func() time.Time, sleep func(time.Duration)) (bool, error) {
	deadline := now().Add(fetchGroupExitGrace)
	for {
		absent, err := fetchGroupAbsent(pid, signal)
		if absent || err != nil {
			return absent, err
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			return false, nil
		}
		sleep(min(fetchGroupProbeInterval, remaining))
	}
}
