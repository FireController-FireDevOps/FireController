package publicview

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestVisibleWorkersRequireHeldRoleOrVisibleJob(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().Exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Project',1,'owner/repo');
 INSERT INTO workers VALUES('p','held','Active'),('p','retired','Retired'),('p','working','Working');
 INSERT INTO project_roles VALUES ('p','coordinator','held',1,'actor','2026-11-01T00:00:00Z'),('p','review-queue-owner','retired',1,'actor','2026-11-01T00:00:00Z');
 INSERT INTO worker_retirements VALUES('p','retired','2026-11-01T00:00:00Z','actor');
 INSERT INTO jobs VALUES ('p','visible','Shown','','working','blocked',1,'2026-11-01T00:00:00Z','2026-11-01T00:00:00Z'),
 ('p','hidden','Hidden','','retired','active',1,'2026-11-01T00:00:00Z','2026-11-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	var allowed access
	allowed.ProjectID = "p"
	allowed.Index.Workers = true
	allowed.shown.ids = map[string]bool{"visible": true}
	s := New(store, nil, nil)
	got, err := s.visibleWorkers(ctx, allowed)
	if err != nil || len(got) != 2 || !got["held"] || !got["working"] {
		t.Fatalf("visible workers %v, err %v", got, err)
	}
}
