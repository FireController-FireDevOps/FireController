package instancehealth_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/inbox"
	"github.com/benhook1013/FireController/internal/instancehealth"
)

func TestChangedBranchFailureAfterManualCloseHasSingleContactOpening(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home + "/health"
	if w := f.do(http.MethodPut, base+"/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home, "operators": []string{f.operator},
	}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.operator); err != nil {
		t.Fatal(err)
	}

	p := &branchFixture{head: strings.Repeat("a", 40), red: true, name: "first-build"}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time { return now }, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	var prior string
	if err := f.store.DB().QueryRow(`SELECT id FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open'`).Scan(&prior); err != nil {
		t.Fatal(err)
	}
	if w := f.doKey(http.MethodPost, base+"/issues/"+prior+"/resolve", f.admin, f.operator, "close-first-branch-issue",
		map[string]string{"note": "checked first build"}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	p.name = "second-build"
	now = now.Add(time.Minute)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=?
 AND body LIKE '%second-build%'`, f.home, f.operator).Scan(&count); err != nil || count != 1 {
		t.Fatalf("changed failure messages=%d want 1: %v", count, err)
	}
}
