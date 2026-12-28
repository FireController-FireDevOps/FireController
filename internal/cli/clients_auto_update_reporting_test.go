//go:build linux || darwin

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

func TestClientsAutoUpdateReportsSavedSettingWhenStatusFails(t *testing.T) {
	for _, choice := range []string{"on", "off"} {
		for _, cancelled := range []bool{false, true} {
			name := choice + "/malformed-state"
			if cancelled {
				name = choice + "/cancelled-status"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					dir := t.TempDir()
					installation := clientupdate.Installation{Root: filepath.Join(dir, "clients")}
					revision := strings.Repeat("a", 40)
					if err := os.MkdirAll(filepath.Join(installation.Root, revision), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(revision, filepath.Join(installation.Root, "current")); err != nil {
						t.Fatal(err)
					}
					profilesFile := filepath.Join(dir, "profiles.json")
					if err := os.WriteFile(profilesFile, []byte(`{"version":1,"profiles":{"fixture":{"server_url":"https://example.invalid","instance_id":"instance","project_id":"project","worker_id":"worker","credential_file":"token"}}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					binding := clientupdate.Binding{ProfilesFile: profilesFile, Profile: "fixture"}
					if choice == "off" {
						if err := installation.SetAutoUpdate(&binding); err != nil {
							t.Fatal(err)
						}
					}
					saved := func() {
						t.Helper()
						actual, err := installation.AutoUpdate()
						if err != nil || choice == "on" && (actual == nil || *actual != binding) || choice == "off" && actual != nil {
							t.Fatalf("setting %s was not saved: %v, err=%v", choice, actual, err)
						}
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					var stdout, stderr bytes.Buffer
					args := []string{"clients", "auto-update", choice, "--root", installation.Root, "--profiles-file", profilesFile, "--profile", "fixture"}
					wantCode, wantDiagnostic, wantCause := ExitConfig, "client_update_failed", "invalid update state"
					var code int
					if cancelled {
						// Hold the same real helper-transition lock as StatusContext.
						// The setting can be saved first, but status cannot finish.
						lock, err := os.OpenFile(filepath.Join(installation.Root, ".helper.lock"), os.O_CREATE|os.O_RDWR, 0o600)
						if err != nil {
							t.Fatal(err)
						}
						defer lock.Close()
						if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
							t.Fatal(err)
						}
						done := make(chan int, 1)
						go func() { done <- RunContext(ctx, args, nil, &stdout, &stderr) }()
						synctest.Wait()
						saved()
						select {
						case got := <-done:
							t.Fatalf("status bypassed held helper lock: %d", got)
						default:
						}
						cancel()
						synctest.Wait()
						select {
						case code = <-done:
						default:
							t.Fatal("status ignored cancellation after the setting was saved")
						}
						wantCode, wantDiagnostic, wantCause = ExitCancelled, "cancelled", "context canceled"
					} else {
						if err := os.WriteFile(filepath.Join(installation.Root, "update-state.json"), []byte("{"), 0o600); err != nil {
							t.Fatal(err)
						}
						code = RunContext(ctx, args, nil, &stdout, &stderr)
					}
					saved()
					var got struct {
						Error diagnostic `json:"error"`
					}
					if err := json.Unmarshal(stderr.Bytes(), &got); err != nil || code != wantCode || stdout.Len() != 0 ||
						got.Error.Code != wantDiagnostic || !strings.Contains(got.Error.Message, "setting was saved as "+choice) ||
						!strings.Contains(got.Error.Message, "status could not be read") || !strings.Contains(got.Error.Message, wantCause) ||
						!strings.Contains(got.Error.Action, "clients status") {
						t.Fatalf("code=%d stdout=%s stderr=%s decode=%v", code, &stdout, &stderr, err)
					}
				})
			})
		}
	}
}
