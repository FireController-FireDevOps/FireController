//go:build linux || darwin

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

func TestClientsExplicitStatusRootDoesNotRequireHome(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "clients")
	revision := strings.Repeat("a", 40)
	if err := os.MkdirAll(filepath.Join(root, revision), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(revision, filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	installation := clientupdate.Installation{Root: root}
	binding := clientupdate.Binding{ProfilesFile: filepath.Join(dir, "profiles.json"), Profile: "fixture"}
	if err := installation.SetAutoUpdate(&binding); err != nil {
		t.Fatal(err)
	}

	// The Go Linux/macOS home lookup must really fail for this test;
	// status has all the location information it needs in its root.
	t.Setenv("HOME", "")
	if _, err := os.UserHomeDir(); err == nil {
		t.Fatal("fixture did not remove home discovery")
	}
	var out, diagnostic bytes.Buffer
	code := RunContext(t.Context(), []string{"clients", "status", "--root", root}, nil, &out, &diagnostic)
	if code != ExitSuccess {
		t.Fatalf("code=%d out=%s diagnostic=%s", code, &out, &diagnostic)
	}
	var status clientupdate.Status
	if err := json.Unmarshal(out.Bytes(), &status); err != nil || status.Root != root ||
		status.SourceRevision != revision || !status.AutoUpdate || status.FollowedProfile != "fixture" {
		t.Fatalf("status=%+v err=%v", status, err)
	}

	// Without an explicit root the ordinary home lookup is still required.
	// Install/prune also require home to find launchers; their explicit root
	// must not silently turn an empty Home into a relative launcher path.
	for _, args := range [][]string{
		{"clients", "status"},
		{"clients", "update", "--root", root, "--bundle", filepath.Join(dir, "missing.tar.gz"), "--sha256", strings.Repeat("a", 64), "--source", revision},
		{"clients", "prune", "--root", root, "--source", revision},
	} {
		out.Reset()
		diagnostic.Reset()
		if code := RunContext(t.Context(), args, nil, &out, &diagnostic); code != ExitConfig || out.Len() != 0 || !strings.Contains(diagnostic.String(), "HOME") {
			t.Fatalf("%v did not retain home discovery: code=%d out=%s diagnostic=%s", args, code, &out, &diagnostic)
		}
	}
	if got := installation.Current(); got != revision {
		t.Fatalf("refused update/prune changed current selection: %q", got)
	}

	// A normal unqualified status still discovers the standard home root.
	home := filepath.Join(dir, "home")
	t.Setenv("HOME", home)
	out.Reset()
	diagnostic.Reset()
	if code := RunContext(t.Context(), []string{"clients", "status"}, nil, &out, &diagnostic); code != ExitSuccess {
		t.Fatalf("normal home discovery failed: code=%d out=%s diagnostic=%s", code, &out, &diagnostic)
	}
	status = clientupdate.Status{}
	if err := json.Unmarshal(out.Bytes(), &status); err != nil || status.Root != filepath.Join(home, ".local", "lib", "firecontroller") {
		t.Fatalf("default root status=%+v err=%v", status, err)
	}
}
