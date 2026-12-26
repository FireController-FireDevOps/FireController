package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/search"
)

// The selected import boundary is installed but deliberately not advertised
// to ordinary project-scoped route discovery. Both properties matter.
func TestDaemonPrivateSelectedImportRoutes(t *testing.T) {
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
	for _, route := range mux.Index().Routes {
		if strings.Contains(route.Path, "/coordination/imports") || strings.Contains(route.Path, "/map/import") {
			t.Fatalf("private import route included in discovery: %v", route)
		}
	}
	for _, route := range []struct{ method, path string }{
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
		if out.Code != http.StatusUnauthorized && out.Code != http.StatusForbidden {
			t.Fatalf("private route not installed or not authenticated: %s %s status=%d", route.method, route.path, out.Code)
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
	mux := newDaemonRoutes(t.Context(), store, execution, nil)
	search.New(store, dir).Register(mux)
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
		"POST /api/v1/projects/{project_id}/coordination/imports/apply":  "private",
		"GET /api/v1/projects/{project_id}/search":                       "client",
		"GET /api/v1/projects/{project_id}/changes":                      "client",
	} {
		if seen[pattern] != class {
			t.Fatalf("mounted current route %s: %s, expected %s", pattern, seen[pattern], class)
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
