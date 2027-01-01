package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/clientbundle"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/oauth"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicture"
	"github.com/FireController-FireDevOps/FireController/internal/permissions"
	"github.com/FireController-FireDevOps/FireController/internal/removed"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/search"
)

// The four retired feature families are unmounted, return static 410 metadata
// to old clients, and are not advertised in either route inventory.
func TestDaemonRetiredFeatureRoutes(t *testing.T) {
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	execution, err := reviewexec.New(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := newDaemonRoutes(t.Context(), store, execution, nil)
	for _, route := range mux.ClassifiedRoutes() {
		_, path, _ := strings.Cut(route.Pattern, " ")
		if _, ok := removed.Path(path); ok {
			t.Fatalf("retired route still mounted: %v", route)
		}
	}
	for _, route := range mux.Index().Routes {
		if _, ok := removed.Path(route.Path); ok {
			t.Fatalf("retired route advertised: %v", route)
		}
	}
	for _, route := range []struct{ method, path string }{
		{"POST", "history/collections"},
		{"GET", "history/collections/history_collection_old/pages"},
		{"GET", "tracking/items"},
		{"POST", "tracking/batch"},
		{"GET", "coordination/imports"},
		{"POST", "coordination/imports/preview"},
		{"POST", "coordination/imports/apply"},
		{"POST", "map/import/preview"},
		{"POST", "map/import"},
		{"GET", "map/imports/source"},
		{"GET", "map/imports/source/history"},
		{"GET", "map/imports/source/history/1"},
	} {
		req := httptest.NewRequest(route.method, "/api/v1/projects/private-project/"+route.path, nil)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if out.Code != http.StatusGone || json.Unmarshal(out.Body.Bytes(), &body) != nil || body.Error.Code != removed.Code || !strings.Contains(body.Error.Message, "Stored records are kept") || !strings.Contains(body.Error.Message, "Do not retry") {
			t.Fatalf("retired route response: %s %s status=%d body=%s", route.method, route.path, out.Code, out.Body.String())
		}
	}
}

// Mirror production registration after the base daemon routes. The local
// index needs no provider to prove its route metadata and access refusal.
func TestDaemonSearchAndChangesRouteIndex(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	execution, err := reviewexec.New(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := newDaemonRoutes(t.Context(), store, execution, nil)
	search.New(store, dir).Register(mux)
	for _, suffix := range []string{"search", "changes"} {
		path := "/api/v1/projects/{project_id}/" + suffix
		count := 0
		for _, route := range mux.Index().Routes {
			if route.Method == http.MethodGet && route.Path == path {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("route %s count %d", path, count)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/projects/private-project/"+suffix, nil))
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
			t.Fatalf("route %s not authenticated: %d", path, w.Code)
		}
	}
}

// This fixture mounts the real daemon route composition without a provider or
// listener. The diagnostic is intentionally not an HTTP endpoint.
func TestMountedRouteInventory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	execution, err := reviewexec.New(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	hook := http.NotFoundHandler()
	mux := newDaemonRoutesWithPagePictures(t.Context(), store, execution, hook, nil, pagepicture.Config{})
	search.New(store, dir).Register(mux)
	oauth.New(store, "https://fixture.invalid").Register(mux)
	seen := map[string]string{}
	for _, route := range mux.ClassifiedRoutes() {
		if seen[route.Pattern] != "" {
			t.Fatal("duplicate classified registration", route)
		}
		if route.Class != "client" && route.Class != "private" && route.Class != "public" {
			t.Fatal("unknown class", route)
		}
		seen[route.Pattern] = route.Class
		t.Logf("%s\t%s", route.Class, route.Pattern)
	}
	for pattern, class := range map[string]string{
		"GET /api/v1/projects/{project_id}/wake/attention/stream":        "private",
		"PUT /api/v1/projects/{project_id}/wake/approvals/{worker_id}":   "private",
		"GET /api/v1/projects/{project_id}/workers/{worker_id}/delivery": "client",
		"GET /api/v1/projects/{project_id}/search":                       "client",
		"GET /api/v1/projects/{project_id}/changes":                      "client",
	} {
		if seen[pattern] != class {
			t.Fatalf("mounted current route %s: %s, expected %s", pattern, seen[pattern], class)
		}
	}
	// Mounting already refuses a route the permission table lacks. A row left
	// behind by a removed route must go too, apart from these optional routes.
	for _, pattern := range permissions.HTTPPatterns() {
		optional := pattern == "POST /api/v1/projects/{project_id}/reviews/ci/named-watch" ||
			strings.HasPrefix(pattern, "GET /api/v1/client-bundles")
		if (seen[pattern] == "") != optional {
			t.Errorf("permission row %s: mounted=%t optional=%t", pattern, seen[pattern] != "", optional)
		}
	}
	for _, route := range mux.Index().Routes {
		pattern := route.Method + " " + route.Path
		if strings.HasSuffix(route.Path, "/") {
			pattern += "{$}"
		}
		if seen[pattern] != "client" && seen[pattern] != "public" {
			t.Fatalf("advertised route absent or private: %s", pattern)
		}
	}
}

// Check the optional registrations too. No provider operation or bundle
// download is needed to mount their actual handlers.
func TestMountedRouteInventoryWithOptions(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cap := reviewexec.Capability{ID: "test-capability", Provider: "coderabbit", Account: "test-account", Channels: []string{"cli", "hosted"}, Fingerprint: strings.Repeat("f", 64)}
	execution, err := reviewexec.New(store, []reviewexec.Capability{cap})
	if err != nil {
		t.Fatal(err)
	}
	execution.SetNamedCIWatchReader(cap.ID, 1, &reviewprovider.GitHub{})
	mux := newDaemonRoutesWithPagePictures(ctx, store, execution, http.NotFoundHandler(), nil, pagepicture.Config{})
	search.New(store, t.TempDir()).Register(mux)
	oauth.New(store, "https://fixture.invalid").Register(mux)
	clientbundle.Register(mux, store, &clientbundle.Catalog{}, ctx)
	seen := make(map[string]bool)
	for _, route := range mux.ClassifiedRoutes() {
		rule, ok := permissions.HTTP(route.Pattern)
		if !ok || rule.Class != route.Class || seen[route.Pattern] {
			t.Fatalf("unclassified, mismatched or duplicate registration: %+v", route)
		}
		seen[route.Pattern] = true
	}
	for _, pattern := range permissions.HTTPPatterns() {
		if !seen[pattern] {
			t.Errorf("unmounted permission: %s", pattern)
		}
	}
}
