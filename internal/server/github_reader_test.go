package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func readerTokenFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "selected.token")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGitHubReaderUsesOnlyTheSelectedFile(t *testing.T) {
	// Empty explicit selection must not discover credentials from ambient CLI
	// conventions, regardless of their content or configured directory.
	t.Setenv("GH_TOKEN", "ignored-ambient-token")
	t.Setenv("GITHUB_TOKEN", "ignored other token that is invalid as a credential")
	t.Setenv("GH_CONFIG_DIR", filepath.Join(t.TempDir(), "must-not-discover"))
	for _, path := range []string{"", readerTokenFile(t, " \tsynthetic-selected-token\n"), readerTokenFile(t, strings.Repeat("a", 4096))} {
		if reader, err := GitHubReader(path); err != nil || reader == nil {
			t.Fatal("selected reader construction failed", err)
		}
	}
}

func TestGitHubReaderRefusesUnsafeSelectedFilesWithoutDisclosure(t *testing.T) {
	for _, kind := range []string{"missing", "directory", "empty", "oversized", "spaces", "embedded-newline", "nonascii", "invalid-utf8", "control", "public", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			const private = "PRIVATE_TOKEN_CONTENT"
			path := filepath.Join(t.TempDir(), "PRIVATE_SELECTED_PATH")
			body := private
			switch kind {
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "empty":
				body = " \t\n"
			case "oversized":
				// Keep the disclosure sentinel at the start of the oversized
				// body so even a bounded read that leaks its contents is detected.
				body = private + strings.Repeat("a", 4097-len(private))
			case "spaces":
				body += " other"
			case "embedded-newline":
				body += "\nother"
			case "nonascii":
				body += "雪"
			case "invalid-utf8":
				body += string([]byte{255})
			case "control":
				body += "\x00"
			case "public":
				if runtime.GOOS == "windows" {
					t.Skip("Unix permission mode is not Windows ACL proof")
				}
			case "symlink":
				target := readerTokenFile(t, private)
				if err := os.Symlink(target, path); err != nil {
					t.Skip("symlink creation unavailable")
				}
			}
			if kind != "missing" && kind != "directory" && kind != "symlink" {
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				if kind == "public" {
					if err := os.Chmod(path, 0644); err != nil {
						t.Fatal(err)
					}
				}
			}
			reader, err := GitHubReader(path)
			var failure *core.Error
			if reader != nil || !errors.As(err, &failure) || failure.Code != "configuration_invalid" || strings.Contains(err.Error(), private) || strings.Contains(err.Error(), path) {
				t.Fatal("unsafe credential was adopted or disclosed")
			}
		})
	}
}

// Active pull metadata must still use the adapter's provider-read path.
// Stop at the local gate to exercise that path without contacting GitHub.
func TestGitHubReaderProvidesActivePullRead(t *testing.T) {
	reader, err := GitHubReader(readerTokenFile(t, "synthetic-selected-token"))
	if err != nil {
		t.Fatal(err)
	}
	stopped := errors.New("synthetic gate refusal")
	called := 0
	reader.SetReadGate(func(context.Context) error { called++; return stopped })
	if _, err := reader.Pull(t.Context(), "synthetic/repository", 42); !errors.Is(err, stopped) || called != 1 {
		t.Fatalf("active pull metadata did not reach the selected adapter gate: calls=%d, err=%v", called, err)
	}
}
