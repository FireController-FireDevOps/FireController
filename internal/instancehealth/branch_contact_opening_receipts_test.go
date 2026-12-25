package instancehealth_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestBranchContactOpeningsRetainRotatedRecipientsDuringOperatorRetry(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home)
	p := &pruningWorkflowCI{}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator, f.observer}}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.operator)
	exec(`CREATE TRIGGER reject_operator_branch_opening BEFORE INSERT ON inbox_messages
 WHEN NEW.body LIKE 'FireController health issue opened%' BEGIN SELECT RAISE(ABORT,'synthetic temporary operator refusal'); END`)
	p.tick = 1
	if err := m.Check(t.Context()); !errors.Is(err, instancehealth.ErrScheduledInbox) {
		t.Fatalf("expected refused operator opening: %v", err)
	}
	if got := pending(t, f.store, f.operator); len(got) != 1 || !strings.HasPrefix(got[0], "Branch develop is red") {
		t.Fatalf("first contact should commit independently: %v", got)
	}
	exec(`UPDATE project_roles SET worker_id=? WHERE project_id=? AND role='contact'`, f.observer, f.home)
	exec(`DROP TRIGGER reject_operator_branch_opening`)
	p.tick = 2
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, worker := range []string{f.operator, f.observer} {
		if got := pending(t, f.store, worker); len(got) != 1 || !strings.HasPrefix(got[0], "Branch develop is red") {
			t.Fatalf("worker %s expected one contact opening and no duplicate: %v", worker, got)
		}
	}
	var notified string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT notified_at FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'`, f.home+" develop").Scan(&notified); err != nil || notified == "" {
		t.Fatalf("operator opening should be complete after contact rotation: notified_at=%q err=%v", notified, err)
	}
}

func TestBranchContactOpeningSurvivesHeadOnlyDrift(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home)
	exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.operator)
	p := &branchFixture{head: strings.Repeat("a", 40), red: true, name: "same-build"}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := pending(t, f.store, f.operator); len(got) != 1 || !strings.HasPrefix(got[0], "Branch develop is red") {
		t.Fatalf("expected initial contact notice: %v", got)
	}
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator, f.observer}}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	p.head = strings.Repeat("b", 40)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := pending(t, f.store, f.operator); len(got) != 1 {
		t.Fatalf("new head repeated opening to the contact: %v", got)
	}
	if got := pending(t, f.store, f.observer); len(got) != 1 || !strings.HasPrefix(got[0], "FireController health issue opened") {
		t.Fatalf("uncovered operator did not receive its opening: %v", got)
	}
}
