package presentation_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
)

func TestFirstPresentationInstallProjectsExistingCoreWorkers(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	token, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, store: store, admin: strings.TrimSpace(string(token))}
	f.mount()
	project := f.newProject("one")
	path := "/api/v1/projects/" + project + "/workers"
	create := func(key, name string) string {
		t.Helper()
		response := f.call(http.MethodPost, path, f.admin, key, map[string]string{"name": name})
		expect(t, response, http.StatusOK)
		var worker struct{ ID string }
		decode(t, response, &worker)
		return worker.ID
	}
	active, retired := create("existing-active", "Active"), create("existing-retired", "Retired")
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO worker_retirements(project_id,worker_id,retired_at,actor_id) VALUES(?,?,?,?)`,
		project, retired, "2026-12-05T21:58:00Z", "test"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := presentation.EnsureSchema(ctx, store); err != nil {
			t.Fatal("first optional installation or repeat current validation failed:", err)
		}
		var id, name string
		var count int
		if err := store.DB().QueryRowContext(ctx, `SELECT id,name,count(*) OVER() FROM active_worker_display WHERE project_id=?`,
			project).Scan(&id, &name, &count); err != nil || id != active || name != "Active" || count != 1 {
			t.Fatalf("expected exactly the existing active worker: %q %q %d %v", id, name, count, err)
		}
	}
}
