package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/reviewexec"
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
