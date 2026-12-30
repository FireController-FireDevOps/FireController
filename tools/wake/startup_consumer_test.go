//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestConsumerOwnershipPrecedesTrial(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	count := 0
	start := func(ctx context.Context, key string) error {
		if key != wakeHelperKey(filepath.Join(base, "fc-wake"), "host") {
			t.Fatal("unexpected consumer key")
		}
		count++
		if release, err := lockState(filepath.Join(base, "fc-wake", "consumer.lock")); !errors.Is(err, syscall.EWOULDBLOCK) {
			if release != nil {
				release()
			}
			t.Fatal("counted start before locking", err)
		}
		return nil
	}
	if err := verifyPrivateWakeDirectory(base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "fc-wake")); !os.IsNotExist(err) {
		t.Fatal("verification created state", err)
	}
	release, err := startConsumer(t.Context(), base, "Host", start)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err = startConsumer(t.Context(), base, "host", start); !errors.Is(err, syscall.EWOULDBLOCK) || count != 1 {
		t.Fatal("second consumer counted", count, err)
	}
	release()
	if _, err = startConsumer(t.Context(), base, "host", func(context.Context, string) error { return os.ErrInvalid }); !errors.Is(err, os.ErrInvalid) {
		t.Fatal(err)
	}
	release2, err := startConsumer(t.Context(), base, "host", start)
	if err != nil || count != 2 {
		t.Fatal("failed trial kept lock", count, err)
	}
	release2()
}
func TestWakeConsumerLockClosesOnExec(t *testing.T) {
	const stageEnv = "FC_TEST_WAKE_CONSUMER_EXEC_STAGE"
	const pathEnv = "FC_TEST_WAKE_CONSUMER_EXEC_PATH"
	if stage := os.Getenv(stageEnv); stage != "" {
		release, err := lockState(os.Getenv(pathEnv))
		if err != nil {
			t.Fatalf("handover stage %s could not acquire consumer ownership: %v", stage, err)
		}
		// This defer must not run when exec succeeds. The file descriptor
		// must close automatically as it does during the actual update.
		defer release()
		if stage == "replacement" {
			return
		}
		if stage != "original" {
			t.Fatal("unknown handover stage", stage)
		}
		if err := os.Setenv(stageEnv, "replacement"); err != nil {
			t.Fatal(err)
		}
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		t.Fatal("exec did not replace the process", executeInstalledHelper(executable, []string{executable, "-test.run=^TestWakeConsumerLockClosesOnExec$"}, os.Environ()))
	}
	path := filepath.Join(t.TempDir(), "consumer.lock")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWakeConsumerLockClosesOnExec$")
	cmd.Env = append(os.Environ(), stageEnv+"=original", pathEnv+"="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the real exec handover did not release consumer ownership: %v\n%s", err, out)
	}
}
