package clientbundle

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
)

func TestBundlesNeedACredentialAndTheOfferedDigest(t *testing.T) {
	dir, data := t.TempDir(), filepath.Join(t.TempDir(), "data")
	digest := strings.Repeat("d", 64)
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
		_ = response.Body.Close()
		if response.StatusCode != request.status {
			t.Errorf("%q: %d, want %d", request.path, response.StatusCode, request.status)
		}
	}

	// A folder that does not hold what its manifest says offers nothing.
	if err := os.WriteFile(filepath.Join(dir, "firecontroller-linux-amd64.tar.gz"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if catalog, err := Load(dir); err == nil || catalog.manifest.SourceRevision != "" {
		t.Fatal("a mismatched bundle was offered", err)
	}
	if catalog, err := Load(filepath.Join(dir, "missing")); err != nil || catalog.manifest.SourceRevision != "" {
		t.Fatal(err)
	}
}
