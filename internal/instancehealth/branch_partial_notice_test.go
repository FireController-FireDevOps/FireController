package instancehealth_test

import (
	"context"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/inbox"
	"github.com/benhook1013/FireController/internal/instancehealth"
	"github.com/benhook1013/FireController/internal/reviewprovider"
)

type twoWorkflowCI struct{ aRerun, bRed bool }

func (twoWorkflowCI) BranchRepository(ctx context.Context, repository string) (reviewprovider.Repository, error) {
	return (&branchFixture{}).BranchRepository(ctx, repository)
}

func (twoWorkflowCI) BranchHead(context.Context, string, string) (string, error) {
	return strings.Repeat("a", 40), nil
}

func (p *twoWorkflowCI) ActionsRunsForHead(_ context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	a := reviewprovider.ActionsHeadRun{CheckSuiteID: 10, WorkflowID: 100, RunAttempt: 1, Status: "completed", Conclusion: "failure", Event: "push", HeadBranch: "develop"}
	if p.aRerun {
		a.RunAttempt, a.Status, a.Conclusion = 2, "queued", ""
	}
	b := reviewprovider.ActionsHeadRun{CheckSuiteID: 20, WorkflowID: 200, RunAttempt: 1, Status: "completed", Conclusion: "success", Event: "push", HeadBranch: "develop"}
	if p.bRed {
		b.Conclusion = "failure"
	}
	return reviewprovider.ActionsHeadInventory{Repository: repo, RepositoryID: id, HeadSHA: head, Runs: []reviewprovider.ActionsHeadRun{a, b}}, nil
}

func (p *twoWorkflowCI) CIResults(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	b := "success"
	if p.bRed {
		b = "failure"
	}
	return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head, Checks: []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: "First", Status: "completed", Conclusion: "failure"},
		{ID: 2, SuiteID: 20, Name: "Second", Status: "completed", Conclusion: b},
	}}, nil
}

func TestBranchContactReceivesNewExactRedWhilePriorFailureIsUnconfirmed(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.observer); err != nil {
		t.Fatal(err)
	}
	provider := &twoWorkflowCI{}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return provider }})
	check := func() {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	check()
	provider.aRerun, provider.bRed = true, true
	check()
	check()
	provider.bRed = false
	check()
	got := pending(t, f.store, f.observer)
	if len(got) != 2 || !strings.HasSuffix(got[0], "Failed checks: First.") || !strings.HasSuffix(got[1], "Failed checks: Second.") {
		t.Fatalf("want original A and one notice for newly verified B only: %v", got)
	}
	var retained string
	if err := f.store.DB().QueryRow(`SELECT json_extract(value,'$.failed') FROM metadata WHERE key=?`,
		"instance_health:branch_ci:"+f.home+" develop").Scan(&retained); err != nil || retained != `["First","Second"]` {
		t.Fatalf("expected both failures retained until qualified recovery: %s err=%v", retained, err)
	}
}
