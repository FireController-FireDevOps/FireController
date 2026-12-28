//go:build unix

package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

func TestClientsUpdateExplicitProfileOverridesFollowedBinding(t *testing.T) {
	dir := t.TempDir()
	installation := clientupdate.Installation{Root: filepath.Join(dir, "clients")}
	revision := strings.Repeat("a", 40)
	if err := os.MkdirAll(filepath.Join(installation.Root, revision), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(revision, filepath.Join(installation.Root, "current")); err != nil {
		t.Fatal(err)
	}
	var callsA, callsB atomic.Int32
	entries := map[string]any{}
	for _, tc := range []struct {
		name  string
		calls *atomic.Int32
	}{
		{"A", &callsA}, {"B", &callsB},
	} {
		token := "fixture-profile-" + tc.name + "-token"
		credential := filepath.Join(dir, "token-"+tc.name)
		if err := os.WriteFile(credential, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		instance := "instance-" + tc.name
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("wrong profile credential")
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/instance":
				_ = json.NewEncoder(w).Encode(map[string]string{"instance_id": instance})
			case "/api/v1/client-bundles":
				tc.calls.Add(1)
				if r.Header.Get("X-FC-Instance") != instance {
					t.Error("wrong profile instance")
				}
				_ = json.NewEncoder(w).Encode(clientbundlemodel.Manifest{Bundles: []clientbundlemodel.Bundle{}})
			default:
				t.Errorf("unexpected request %s", r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		entries[tc.name] = map[string]any{"server_url": server.URL, "instance_id": instance,
			"project_id": "project-" + tc.name, "worker_id": "worker-" + tc.name, "credential_file": credential}
	}
	profilesFile := filepath.Join(dir, "profiles.json")
	data, err := json.Marshal(map[string]any{"version": 1, "profiles": entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilesFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	saved := clientupdate.Binding{ProfilesFile: profilesFile, Profile: "A"}
	if err := installation.SetAutoUpdate(&saved); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, flag, env string
		wantA, wantB    int32
		wantCode        int
	}{
		{name: "environment B", env: "B", wantB: 1, wantCode: ExitSuccess},
		{name: "explicit flag A overrides environment B", flag: "A", env: "B", wantA: 1, wantCode: ExitSuccess},
		{name: "no process selection follows A", wantA: 1, wantCode: ExitSuccess},
		{name: "unknown environment does not silently follow A", env: "missing", wantCode: ExitConfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callsA.Store(0)
			callsB.Store(0)
			args := []string{"clients", "update", "--root", installation.Root, "--profiles-file", profilesFile}
			if tc.flag != "" {
				args = append(args, "--profile", tc.flag)
			}
			env := map[string]string{}
			if tc.env != "" {
				env["FC_PROFILE"] = tc.env
			}
			var out, diagnostic bytes.Buffer
			if code := RunContext(t.Context(), args, env, &out, &diagnostic); code != tc.wantCode {
				t.Fatalf("code=%d out=%s diagnostic=%s", code, &out, &diagnostic)
			}
			if callsA.Load() != tc.wantA || callsB.Load() != tc.wantB {
				t.Fatalf("contacted wrong service: A=%d B=%d", callsA.Load(), callsB.Load())
			}
			followed, err := installation.AutoUpdate()
			if err != nil || followed == nil || *followed != saved {
				t.Fatal("manual selection changed saved automatic binding", followed, err)
			}
		})
	}
}

func TestClientsStatusThroughRunContextWithoutProfile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "clients")
	var out, diagnostic bytes.Buffer
	code := RunContext(t.Context(), []string{"clients", "status", "--root", root}, nil, &out, &diagnostic)
	if code != ExitSuccess {
		t.Fatalf("code=%d out=%s diagnostic=%s", code, &out, &diagnostic)
	}
	var status clientupdate.Status
	if err := json.Unmarshal(out.Bytes(), &status); err != nil || status.Root != root || status.AutoUpdate {
		t.Fatalf("status=%+v err=%v", status, err)
	}
}
