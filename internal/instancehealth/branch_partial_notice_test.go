package instancehealth_test

import (
	"context"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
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
	firstRed := pending(t, f.store, f.observer)
	if len(firstRed) != 2 || !strings.HasSuffix(firstRed[1], "Failed checks: Second.") {
		t.Fatalf("Second must notify on its first exact red poll: %v", firstRed)
	}
	check()
	if got := pending(t, f.store, f.observer); len(got) != len(firstRed) {
		t.Fatalf("an identical poll changed the notice count: %v", got)
	}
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

type pruningWorkflowCI struct {
	tick int
	head string
}

func (p *pruningWorkflowCI) BranchRepository(ctx context.Context, repository string) (reviewprovider.Repository, error) {
	return (&branchFixture{}).BranchRepository(ctx, repository)
}
func (p *pruningWorkflowCI) BranchHead(context.Context, string, string) (string, error) {
	if p.head != "" {
		return p.head, nil
	}
	return strings.Repeat("a", 40), nil
}
func (p *pruningWorkflowCI) ActionsRunsForHead(_ context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	inv, _ := p.CIResults(context.Background(), repo, head)
	var runs []reviewprovider.ActionsHeadRun
	for _, check := range inv.Checks {
		runs = append(runs, reviewprovider.ActionsHeadRun{CheckSuiteID: check.ID, WorkflowID: 100 + check.ID, RunAttempt: 1, Status: check.Status, Conclusion: check.Conclusion, Event: "push", HeadBranch: "develop"})
	}
	return reviewprovider.ActionsHeadInventory{Repository: repo, RepositoryID: id, HeadSHA: head, Runs: runs}, nil
}
func (p *pruningWorkflowCI) CIResults(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	a := reviewprovider.CICheckRun{ID: 1, SuiteID: 1, Name: "A", Status: "completed", Conclusion: "failure"}
	b := reviewprovider.CICheckRun{ID: 2, SuiteID: 2, Name: "B", Status: "completed", Conclusion: "failure"}
	c := reviewprovider.CICheckRun{ID: 3, SuiteID: 3, Name: "C", Status: "completed", Conclusion: "success"}
	switch p.tick {
	case 1:
		b.Status, b.Conclusion, c.Conclusion = "queued", "", "failure"
	case 2:
		b.Conclusion, c.Conclusion = "success", "failure"
	case 3:
		b.Conclusion = "success"
	case 4:
		b.Conclusion, c.Conclusion = "success", "failure"
	}
	return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head, Checks: []reviewprovider.CICheckRun{a, b, c}}, nil
}

func TestBranchContactDoesNotRepeatExactSetWhenRetainedFailurePruned(t *testing.T) {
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
	provider := &pruningWorkflowCI{}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return provider }})
	for i, want := range []int{1, 2, 2, 3, 4} {
		provider.tick = i
		if i == 2 {
			provider.head = strings.Repeat("b", 40)
		}
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := pending(t, f.store, f.observer)
		if len(got) != want {
			t.Fatalf("tick %d want %d distinct notices, got %v", i, want, got)
		}
		if latest := got[len(got)-1]; i == 3 && !strings.HasSuffix(latest, "Failed checks: A.") ||
			i == 4 && !strings.HasSuffix(latest, "Failed checks: C, A.") {
			t.Fatalf("tick %d unexpected new notice: %q", i, latest)
		}
		if i == 1 || i == 2 {
			var retained string
			if err := f.store.DB().QueryRow(`SELECT json_extract(value,'$.failed') FROM metadata WHERE key=?`, "instance_health:branch_ci:"+f.home+" develop").Scan(&retained); err != nil {
				t.Fatal(err)
			}
			expected := `["A","B","C"]`
			if i == 2 {
				expected = `["A","C"]`
			}
			if retained != expected || !strings.HasSuffix(got[1], "Failed checks: C, A.") {
				t.Fatalf("tick %d unexpected state %s, notices %v", i, retained, got)
			}
		}
	}
}
