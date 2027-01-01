package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/githubhook"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicture"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
)

func TestGitHubWebhookSecretPrivateFile(t *testing.T) {
	if value, err := loadGitHubWebhookSecret(""); err != nil || value != nil {
		t.Fatal("disabled secret was read", err)
	}
	root := t.TempDir()
	path := filepath.Join(root, "secret")
	for _, tc := range []struct {
		body  string
		valid bool
	}{{strings.Repeat("a", 32), true}, {strings.Repeat("b", 64) + "\n", true}, {strings.Repeat("a", 31), false}, {strings.Repeat("a", 4097), false}, {strings.Repeat("a", 32) + "\nother", false}, {strings.Repeat("a", 32) + " ", false}} {
		if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		value, err := loadGitHubWebhookSecret(path)
		if (err == nil) != tc.valid || tc.valid && string(value) != strings.TrimSuffix(tc.body, "\n") {
			t.Fatal("secret boundary mismatch", len(tc.body), err)
		}
	}
	if _, err := loadGitHubWebhookSecret("relative-secret"); err == nil {
		t.Fatal("relative secret accepted")
	}
	if _, err := loadGitHubWebhookSecret(root); err == nil {
		t.Fatal("directory accepted")
	}
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(path, []byte(strings.Repeat("a", 32)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := loadGitHubWebhookSecret(path); err == nil {
			t.Fatal("public secret accepted")
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "secret-link")
		if err := os.Symlink(path, link); err != nil {
			t.Fatal(err)
		}
		if _, err := loadGitHubWebhookSecret(link); err == nil {
			t.Fatal("symbolic link accepted")
		}
	}
}

// The route exists only with a configured secret, and needs GitHub's signature
// instead of a worker credential.
func TestGitHubWebhookRouteFollowsConfiguration(t *testing.T) {
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	execution, err := reviewexec.New(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(strings.Repeat("s", 32))
	handler, err := githubhook.New(secret, execution.QueueGitHubHint)
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"zen":"synthetic"}`
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	for _, tc := range []struct {
		name, signature string
		hook            http.Handler
		want            int
	}{
		{"signed ping", hex.EncodeToString(mac.Sum(nil)), handler, http.StatusNoContent},
		{"wrong signature", strings.Repeat("0", 64), handler, http.StatusUnauthorized},
		{"not configured", hex.EncodeToString(mac.Sum(nil)), nil, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := newDaemonRoutesWithPagePictures(t.Context(), store, execution, tc.hook, nil, pagepicture.Config{})
			r := httptest.NewRequest(http.MethodPost, "/api/v1/hooks/github", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-GitHub-Event", "ping")
			r.Header.Set("X-GitHub-Delivery", "11111111-2222-4333-8444-000000000001")
			r.Header.Set("X-Hub-Signature-256", "sha256="+tc.signature)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
		})
	}
}
