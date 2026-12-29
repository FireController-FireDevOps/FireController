package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/offsite"
	"golang.org/x/sys/unix"
)

func TestOffsiteBatchDeployCancellationRequestsServiceRetryOnlyWhenEnabled(t *testing.T) {
	// The lease rejects symlink ancestors, including aliases in TMPDIR.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The phase lease's directory must not be writable by others; t.TempDir
	// follows the process umask, so set the mode explicitly.
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	leasePath := filepath.Join(dir, "phase.lock")
	lease, err := os.OpenFile(leasePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	request := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
	if err := unix.FcntlFlock(lease.Fd(), unix.F_OFD_SETLK, &request); err != nil {
		t.Fatal(err)
	}

	configPath := filepath.Join(dir, "destination.json")
	batchPath := filepath.Join(dir, "batch.json")
	config := offsite.Config{
		Version: 1, SourceRoot: filepath.Join(dir, "source"), StateDir: filepath.Join(dir, "destination"),
		InstanceID: "instance_" + strings.Repeat("a", 32), Remote: "cloud:backups",
		RcloneBinary: filepath.Join(dir, "rclone"), RcloneConfig: filepath.Join(dir, "credentials"),
		Keep: 1, Timeout: "1m", MaxBundleBytes: 1 << 20,
	}
	batch := offsite.BatchConfig{
		Version: 1, StateDir: filepath.Join(dir, "batch"), Configs: []string{configPath},
		PhaseLease: leasePath, MinFreeBytes: 1,
	}
	for path, value := range map[string]any{configPath: config, batchPath: batch} {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		optIn string
		exit  int
	}{{"manual", "", 0}, {"service", "1", 75}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FC_OFFSITE_BATCH_RETRY_ON_DEPLOY_CANCEL", tc.optIn)
			var out, diagnostics bytes.Buffer
			exit := run(t.Context(), []string{"backup-push-batch", "--config", batchPath}, &out, &diagnostics)
			var result offsite.BatchResult
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatalf("exit %d output %q diagnostics %q: %v", exit, &out, &diagnostics, err)
			}
			if exit != tc.exit || result.State != backupphase.CancelledByDeploy || len(result.Destinations) != 0 {
				t.Fatalf("exit %d output %q diagnostics %q", exit, &out, &diagnostics)
			}
		})
	}
}
