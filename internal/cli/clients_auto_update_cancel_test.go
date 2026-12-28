//go:build linux || darwin

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

func TestClientsAutoUpdatePreCancelledPreservesBinding(t *testing.T) {
	for _, choice := range []string{"on", "off"} {
		t.Run(choice, func(t *testing.T) {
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
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			var stdout, stderr bytes.Buffer
			args := []string{"clients", "auto-update", choice, "--root", installation.Root, "--profiles-file", profilesFile, "--profile", "fixture"}
			if code := RunContext(ctx, args, nil, &stdout, &stderr); code != ExitCancelled {
				t.Fatalf("code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
			var got struct {
				Error diagnostic `json:"error"`
			}
			if err := json.Unmarshal(stderr.Bytes(), &got); err != nil || got.Error.Code != "cancelled" || stdout.Len() != 0 {
				t.Fatalf("stdout=%s stderr=%s diagnostic=%+v err=%v", &stdout, &stderr, got, err)
			}
			actual, err := installation.AutoUpdate()
			if err != nil || (choice == "on" && actual != nil) || (choice == "off" && (actual == nil || *actual != binding)) {
				t.Fatalf("cancelled %s changed binding: %v, err=%v", choice, actual, err)
			}
		})
	}
}
