package clientbundle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
)

func TestBundlesNeedACredentialAndTheOfferedDigest(t *testing.T) {
	dir, data := t.TempDir(), filepath.Join(t.TempDir(), "data")
	sum := sha256.Sum256([]byte("bundle"))
	digest := hex.EncodeToString(sum[:])
	manifest := `{"source_revision":"` + strings.Repeat("a", 40) + `","bundles":[{"platform":"linux-amd64","sha256":"` + digest + `","bytes":6}]}`
	for name, body := range map[string]string{"manifest.json": manifest, "firecontroller-linux-amd64.tar.gz": "bundle"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	store := fixturestore.Open(t, data, "clientbundle")
	admin, err := os.ReadFile(filepath.Join(data, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, store, catalog, t.Context())
	service := httptest.NewServer(mux)
	defer service.Close()
	for _, request := range []struct {
		path, token string
		status      int
	}{
		{"", strings.TrimSpace(string(admin)), http.StatusOK},
		{"/linux-amd64/" + digest, strings.TrimSpace(string(admin)), http.StatusOK},
		{"/linux-amd64/" + strings.Repeat("e", 64), strings.TrimSpace(string(admin)), http.StatusNotFound},
		{"/darwin-arm64/" + digest, strings.TrimSpace(string(admin)), http.StatusNotFound},
		{"", "unknown", http.StatusUnauthorized},
		{"/linux-amd64/" + digest, "unknown", http.StatusUnauthorized},
	} {
		r, _ := http.NewRequest(http.MethodGet, service.URL+"/api/v1/client-bundles"+request.path, nil)
		r.Header.Set("Authorization", "Bearer "+request.token)
		response, err := service.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		if request.path == "/linux-amd64/"+digest && request.status == http.StatusOK {
			body, err := io.ReadAll(response.Body)
			if err != nil || string(body) != "bundle" {
				_ = response.Body.Close()
				t.Fatalf("digest-matched download: body=%q err=%v", body, err)
			}
		}
		_ = response.Body.Close()
		if response.StatusCode != request.status {
			t.Errorf("%q: %d, want %d", request.path, response.StatusCode, request.status)
		}
	}

	// A folder that does not hold what its manifest says offers nothing,
	// including different bytes of exactly the published length.
	for _, body := range []string{"short", "broken"} {
		if err := os.WriteFile(filepath.Join(dir, "firecontroller-linux-amd64.tar.gz"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if catalog, err := Load(dir); err == nil || catalog.manifest.SourceRevision != "" || len(catalog.manifest.Bundles) != 0 {
			t.Fatal("a mismatched bundle was offered", err)
		}
	}
	if catalog, err := Load(filepath.Join(dir, "missing")); err != nil || catalog.manifest.SourceRevision != "" {
		t.Fatal(err)
	}
}

// A ResponseController-capable writer that blocks only until the lifetime
// callback installs an immediate deadline, like a stalled connection.
type blockedBundleWriter struct {
	header                               http.Header
	started, interrupted, callbackReturn chan struct{}
	deadlines                            atomic.Int64
}

func (w *blockedBundleWriter) Header() http.Header { return w.header }
func (w *blockedBundleWriter) WriteHeader(int)     {}
func (w *blockedBundleWriter) Write([]byte) (int, error) {
	close(w.started)
	<-w.interrupted
	return 0, context.DeadlineExceeded
}
func (w *blockedBundleWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadlines.Add(1)
	if !deadline.After(time.Now()) {
		close(w.interrupted)
		<-w.callbackReturn
	}
	return nil
}

func TestBundleStreamLifetimeInterruptsActiveWrite(t *testing.T) {
	lifetime, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := &blockedBundleWriter{header: make(http.Header), started: make(chan struct{}), interrupted: make(chan struct{}), callbackReturn: make(chan struct{})}
	finished := make(chan struct{})
	go func() {
		streamBundle(w, bytes.NewReader(make([]byte, chunk)), t.Context(), lifetime)
		close(finished)
	}()
	select {
	case <-w.started:
	case <-time.After(time.Second):
		t.Fatal("bundle write did not start")
	}
	cancel()
	select {
	case <-w.interrupted:
	case <-time.After(time.Second):
		t.Fatal("lifetime cancellation did not interrupt active write")
	}
	select {
	case <-finished:
		t.Fatal("handler returned while deadline callback was still active")
	case <-time.After(20 * time.Millisecond):
	}
	close(w.callbackReturn)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("handler did not finish after cancellation callback")
	}
	if w.deadlines.Load() != 2 {
		t.Fatal("normal and cancellation deadlines not both applied", w.deadlines.Load())
	}
}

type finishedBundleWriter struct {
	header    http.Header
	deadlines atomic.Int64
}

func (w *finishedBundleWriter) Header() http.Header              { return w.header }
func (w *finishedBundleWriter) WriteHeader(int)                  {}
func (w *finishedBundleWriter) Write(data []byte) (int, error)   { return len(data), nil }
func (w *finishedBundleWriter) SetWriteDeadline(time.Time) error { w.deadlines.Add(1); return nil }

func TestBundleStreamStopsLifetimeCallbackAfterReturn(t *testing.T) {
	lifetime, cancel := context.WithCancel(t.Context())
	w := &finishedBundleWriter{header: make(http.Header)}
	streamBundle(w, io.LimitReader(strings.NewReader("bundle"), 6), t.Context(), lifetime)
	before := w.deadlines.Load()
	cancel()
	// Cancellation is synchronous only with context propagation, not callback
	// execution. Give an incorrectly retained callback an opportunity to run.
	time.Sleep(20 * time.Millisecond)
	if before != 1 || w.deadlines.Load() != before {
		t.Fatal("lifetime touched a returned writer", before, w.deadlines.Load())
	}
}
