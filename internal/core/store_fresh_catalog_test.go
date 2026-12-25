package core_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func TestFreshCatalogRetainsIncrementalReclamationAndProjectHandlesOnReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	ctx := t.Context()
	open := func(handlesExpected int, check func(*core.Store)) string {
		t.Helper()
		s, err := core.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}()
		var mode, handles int
		var stamp string
		if err := s.DB().QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode); err != nil || mode != 2 {
			t.Fatalf("incremental reclamation unavailable: %d, %v", mode, err)
		}
		if err := s.DB().QueryRowContext(ctx, "SELECT value,(SELECT count(*) FROM project_handles) FROM metadata WHERE key='schema:project_handles'").Scan(&stamp, &handles); err != nil || stamp != "1" || handles != handlesExpected {
			t.Fatalf("unexpected project handle catalog: version=%q, count=%d, err=%v", stamp, handles, err)
		}
		var pages int
		if err := s.DB().QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil || pages <= 0 {
			t.Fatalf("catalog unavailable: page_count=%d, err=%v", pages, err)
		}
		check(s)
		return s.InstanceID()
	}
	var projectID string
	const handle = "retained-project"
	firstID := open(0, func(s *core.Store) {
		admin, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
		if err != nil {
			t.Fatal(err)
		}
		handler := server.New(s, server.WithRepositoryResolver(func(_ context.Context, repository string) (server.RepositoryIdentity, error) {
			return server.RepositoryIdentity{ID: 101, FullName: repository}, nil
		}))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects", strings.NewReader(`{"name":"Retained Project","handle":"retained-project","repository":"owner/retained"}`)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(admin)))
		req.Header.Set("Idempotency-Key", "create-retained-project")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var created struct {
			ID     string
			Handle string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || w.Code != http.StatusOK || created.ID == "" || created.Handle != handle {
			t.Fatalf("ordinary project creation: HTTP %d, err=%v", w.Code, err)
		}
		projectID = created.ID
	})
	reopenedID := open(1, func(s *core.Store) {
		if got, err := s.ResolveProjectID(ctx, handle); err != nil || got != projectID {
			t.Fatalf("reopen lost the original project handle: id=%q err=%v", got, err)
		}
	})
	if firstID == "" || reopenedID != firstID {
		t.Fatal("reopen did not preserve the initialized instance")
	}
}

func TestAllocatedEmptyCatalogKeepsItsReclamationMode(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		value int
	}{
		{"FULL", 1}, {"INCREMENTAL", 2},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx := t.Context()
			dir := filepath.Join(t.TempDir(), "private")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "firecontroller.sqlite")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "PRAGMA auto_vacuum="+tc.mode+"; CREATE TABLE fixture_allocation(x); DROP TABLE fixture_allocation"); err != nil {
				db.Close()
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			store, err := core.Open(ctx, dir)
			if store != nil {
				if closeErr := store.Close(); closeErr != nil {
					t.Fatal(closeErr)
				}
			}
			if tc.value == 2 {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var failure *core.Error
				if !errors.As(err, &failure) || failure.Code != "storage_unavailable" {
					t.Fatalf("unsupported reclamation mode: got %v", err)
				}
			}
			db, err = sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var mode, pages, version int
			for _, check := range []struct {
				query string
				value *int
			}{{"PRAGMA auto_vacuum", &mode}, {"PRAGMA page_count", &pages}, {"PRAGMA user_version", &version}} {
				if err := db.QueryRowContext(ctx, check.query).Scan(check.value); err != nil {
					t.Fatal(err)
				}
			}
			wantVersion := 0
			if tc.value == 2 {
				wantVersion = core.BaseSchemaVersion
			}
			if mode != tc.value || pages == 0 || version != wantVersion {
				t.Fatalf("allocated database: mode=%d pages=%d version=%d, want mode=%d version=%d", mode, pages, version, tc.value, wantVersion)
			}
		})
	}
}
