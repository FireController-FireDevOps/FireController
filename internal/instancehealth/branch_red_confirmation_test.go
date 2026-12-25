package instancehealth_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type supersededRedBranchFixture struct {
	branchFixture
	reads                 int
	companion             bool
	replaceOnConfirmation bool
}

func (f *supersededRedBranchFixture) ActionsRunsForHead(ctx context.Context, repository string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	inv, err := f.branchFixture.ActionsRunsForHead(ctx, repository, id, head)
	f.reads++
	if f.replaceOnConfirmation && f.reads == 2 {
		f.repositoryID = 999
	}
	if f.reads > 2 {
		inv.Runs[0].RunAttempt = 2
		inv.Runs[0].Status, inv.Runs[0].Conclusion = "queued", ""
	}
	if f.companion {
		inv.Runs[2].HeadBranch, inv.Runs[2].WorkflowID = "develop", 300
		inv.Runs[2].RunAttempt = 1
		inv.Runs[2].Status, inv.Runs[2].Conclusion = "completed", "failure"
	}
	return inv, err
}

func TestWatchedBranchRedConfirmationDropsOnlySupersededAttempt(t *testing.T) {
	for _, companion := range []bool{false, true} {
		t.Run(map[bool]string{false: "superseded only", true: "stable companion"}[companion], func(t *testing.T) {
			f := setup(t)
			if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
				t.Fatal(err)
			}
			p := &supersededRedBranchFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true}, companion: companion}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			if err := m.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			if p.reads != 3 {
				t.Fatalf("attempt inventory reads=%d, want 3", p.reads)
			}
			for _, issue := range issues(t, f.store) {
				if issue.Kind != "branch_ci_failed" || issue.State != "open" {
					continue
				}
				if !companion {
					t.Fatal("superseded attempt opened a warning")
				}
				var failed string
				if err := f.store.DB().QueryRow(`SELECT json_extract(value,'$.failed') FROM metadata WHERE key=?`,
					"instance_health:branch_ci:"+f.home+" develop").Scan(&failed); err != nil || failed != `["other branch check"]` {
					t.Fatalf("expected only stable companion failure; got %s, err=%v", failed, err)
				}
				return
			}
			if companion {
				t.Fatal("verified companion failure lost")
			}
		})
	}
}

func TestWatchedBranchRedConfirmationRejectsSameSHAReplacement(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.observer); err != nil {
		t.Fatal(err)
	}
	p := &supersededRedBranchFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true}, companion: true, replaceOnConfirmation: true}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p.reads != 2 || p.repositoryID != 999 {
		t.Fatal("fixture did not replace the repository after red confirmation")
	}
	var count int
	if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM metadata WHERE key=?`,
		"instance_health:branch_ci:"+f.home+" develop").Scan(&count); err != nil || count != 0 {
		t.Fatalf("replacement must not persist branch state: count=%d err=%v", count, err)
	}
	for _, issue := range issues(t, f.store) {
		if issue.Kind == "branch_ci_failed" {
			t.Fatal("replacement repository must not open a warning")
		}
	}
	for _, message := range pending(t, f.store, f.observer) {
		if strings.HasPrefix(message, "Branch develop is red") {
			t.Fatal("replacement repository must not send a notice")
		}
	}
	p.repositoryID, p.replaceOnConfirmation = 0, false
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := pending(t, f.store, f.observer); len(got) != 1 || !strings.Contains(got[0], "Failed checks: other branch check.") {
		t.Fatalf("stable repository did not notify the same eligible contact: %v", got)
	}
}

type movingRedStatusFixture struct {
	branchFixture
	statusReads int
	supersedeAt int
}

func (p *movingRedStatusFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	inv, err := p.branchFixture.CIResults(ctx, repo, head)
	p.statusReads++
	inv.Statuses = []reviewprovider.CICommitStatus{{ID: 1, Context: "external", State: "failure"}}
	if p.statusReads >= p.supersedeAt {
		inv.Statuses = append(inv.Statuses, reviewprovider.CICommitStatus{ID: 2, Context: "EXTERNAL", State: "success"})
	}
	return inv, err
}

func TestWatchedBranchRedConfirmationDropsOnlySupersededStatus(t *testing.T) {
	for _, companion := range []bool{false, true} {
		t.Run(map[bool]string{false: "status only", true: "stable Actions companion"}[companion], func(t *testing.T) {
			f := setup(t)
			if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
				t.Fatal(err)
			}
			wantReads := 2
			if companion {
				wantReads = 3 // The status may move during the exact Actions recheck.
			}
			p := &movingRedStatusFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: companion, statusOnly: !companion}, supersedeAt: wantReads}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			if err := m.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			if p.statusReads != wantReads {
				t.Fatalf("status inventory reads=%d, want %d", p.statusReads, wantReads)
			}
			for _, issue := range issues(t, f.store) {
				if issue.Kind != "branch_ci_failed" || issue.State != "open" {
					continue
				}
				if !companion {
					t.Fatal("superseded status opened a warning")
				}
				var failed string
				if err := f.store.DB().QueryRow(`SELECT json_extract(value,'$.failed') FROM metadata WHERE key=?`,
					"instance_health:branch_ci:"+f.home+" develop").Scan(&failed); err != nil || failed != `["real check"]` {
					t.Fatalf("expected only stable Actions failure; got %s, err=%v", failed, err)
				}
				return
			}
			if companion {
				t.Fatal("verified Actions failure lost")
			}
		})
	}
}

type lateIndexedCheckFixture struct {
	supersededRedBranchFixture
	statusReads int
	failEarly   bool
}

func (p *lateIndexedCheckFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	inv, err := p.branchFixture.CIResults(ctx, repo, head)
	p.statusReads++
	if p.failEarly && p.statusReads == 2 {
		return reviewprovider.CIResultInventory{}, errors.New("synthetic temporary status read failure")
	}
	inv.Statuses = []reviewprovider.CICommitStatus{{ID: 7, Context: "external", State: "failure"}}
	if p.statusReads == 3 {
		inv.Checks = append(inv.Checks, reviewprovider.CICheckRun{ID: 8, SuiteID: 10, Name: "real check", Status: "queued"})
	}
	return inv, err
}

func (p *lateIndexedCheckFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	inv, err := p.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
	inv.Runs[2].HeadBranch, inv.Runs[2].WorkflowID = "develop", 300
	return inv, err
}

func TestWatchedBranchLateIndexedCheckPreservesIndependentFailures(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &lateIndexedCheckFixture{supersededRedBranchFixture: supersededRedBranchFixture{
		branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true},
	}, failEarly: true}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	var failed string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT json_extract(value,'$.failed') FROM metadata WHERE key=?`,
		"instance_health:branch_ci:"+f.home+" develop").Scan(&failed); err != nil || failed != `["external","other branch check"]` {
		t.Fatalf("expected only independent failures: got %s err=%v", failed, err)
	}
}
