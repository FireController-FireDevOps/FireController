//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func startupConsumerFixture(t *testing.T, server string, writeCredential bool) (file, key, lock string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "state")
	t.Setenv("XDG_STATE_HOME", base)
	file = filepath.Join(root, "profiles.json")
	profiles := fmt.Sprintf(`{"version":1,"profiles":{"manager":{"server_url":%q,"instance_id":"instance-fixture","project_id":"project-fixture","worker_id":"worker-one","credential_file":"secret"},"other":{"server_url":%q,"instance_id":"instance-fixture","project_id":"project-fixture","worker_id":"worker-two","credential_file":"secret"}}}`, server, server)
	if err := os.WriteFile(file, []byte(profiles), 0600); err != nil {
		t.Fatal(err)
	}
	if writeCredential {
		if err := os.WriteFile(filepath.Join(root, "secret"), []byte("synthetic-token"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	key = wakeHelperKey("instance-fixture", "project-fixture", strings.ToLower(host))
	lock = filepath.Join(base, "fc-wake", key+".json.lock")
	return file, key, lock
}

func requireStartupConsumerHeld(t *testing.T, lock string) {
	t.Helper()
	if release, err := lockState(lock); err == nil {
		release()
		t.Fatal("startup trial ran before acquiring consumer ownership")
	} else if !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal("consumer lock probe failed", err)
	}
}

func TestDuplicateWakeConsumersDoNotStartTrial(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"instance_id":"instance-fixture"}`)
	}))
	defer server.Close()
	file, key, lock := startupConsumerFixture(t, server.URL, true)
	base, err := wakeStateBase()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preparePrivateWakeDirectory(base); err != nil {
		t.Fatal(err)
	}
	release, err := lockState(lock)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	trials := 0
	start := func(_ context.Context, got string) error {
		trials++
		if got != key {
			t.Errorf("unexpected trial key %q", got)
		}
		return nil
	}
	// More than the entire trial budget, including alternate managers for
	// the same stable project/host consumer.
	for _, name := range []string{"manager", "other", "manager", "other"} {
		err := runWithUpdate(t.Context(), file, name, &selfUpdate{}, start)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatalf("duplicate launch did not reject consumer ownership: %v", err)
		}
	}
	if trials != 0 || requests.Load() != 0 {
		t.Fatalf("duplicates consumed %d trial starts and %d service connections", trials, requests.Load())
	}
	release()
	stop := errors.New("fixture stops after trial start")
	err = runWithUpdate(t.Context(), file, "manager", &selfUpdate{}, func(_ context.Context, got string) error {
		requireStartupConsumerHeld(t, lock)
		trials++
		if got != key {
			t.Fatal("consumer key changed", got)
		}
		return stop
	})
	if !errors.Is(err, stop) || trials != 1 {
		t.Fatalf("exclusive startup did not count exactly once: %v, %d", err, trials)
	}
	reacquired, err := lockState(lock)
	if err != nil {
		t.Fatal("startup failure did not release the lock", err)
	}
	reacquired()
}

func TestWakeStartupStillCountsConfigurationAndConnectionFailures(t *testing.T) {
	file, key, lock := startupConsumerFixture(t, "https://example.invalid", false)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	unbound := unboundWakeHelperKey(file, "missing", strings.ToLower(host))
	calls := 0
	err = runWithUpdate(t.Context(), file, "missing", &selfUpdate{}, func(_ context.Context, got string) error {
		calls++
		if got != unbound {
			t.Fatalf("invalid configuration lost stable unbound key: %q", got)
		}
		return nil
	})
	if err == nil || calls != 1 {
		t.Fatalf("configuration failure lost trial accounting: %v, %d", err, calls)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatal("configuration failure unexpectedly created bound consumer state", err)
	}
	err = runWithUpdate(t.Context(), file, "manager", &selfUpdate{}, func(_ context.Context, got string) error {
		requireStartupConsumerHeld(t, lock)
		calls++
		if got != key {
			t.Fatalf("connection failure lost stable bound key: %q", got)
		}
		return nil
	})
	var clientErr *client.Error
	if !errors.As(err, &clientErr) || clientErr.Code != "credential_unreadable" || calls != 2 {
		t.Fatalf("connection failure lost trial accounting: %v, %d", err, calls)
	}
	release, err := lockState(lock)
	if err != nil {
		t.Fatal("connection failure retained lock", err)
	}
	release()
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
