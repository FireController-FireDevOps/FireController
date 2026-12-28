package offsite

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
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
	rclonePID(t, started)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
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
