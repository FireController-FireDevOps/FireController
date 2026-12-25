package instancehealth_test

import (
	"context"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type terminalBranchReadFixture struct {
	branchFixture
	actionsReads      int
	resultsReads      int
	recoverOnActions  int
	queueOnResults    int
	externalRecovered bool
}

func (p *terminalBranchReadFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	p.resultsReads++
	if p.queueOnResults == p.resultsReads {
		p.pending = true // The older check remains indexed while the rerun queues.
	}
	inv, err := p.branchFixture.CIResults(ctx, repo, head)
	if p.recoverOnActions != 0 {
		status := reviewprovider.CICommitStatus{ID: 1, Context: "external", State: "failure"}
		if p.externalRecovered {
			status.ID, status.State = 2, "success"
		}
		inv.Statuses = []reviewprovider.CICommitStatus{status}
	}
	return inv, err
}

func (p *terminalBranchReadFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	p.actionsReads++
	if p.recoverOnActions == p.actionsReads {
		p.externalRecovered = true
	}
	inv, err := p.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
	if p.pending && len(inv.Runs) != 0 {
		inv.Runs[0].RunAttempt = 2
	}
	return inv, err
}

func TestWatchedBranchRetainsWarningWhenFinalResultsQueueSameHeadRerun(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &terminalBranchReadFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true}}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	openID := func() string {
		t.Helper()
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.Subject == f.home+" develop" && issue.State == "open" {
				return issue.ID
			}
		}
		return ""
	}
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	warning := openID()
	if warning == "" {
		t.Fatal("initial failure did not open a warning")
	}
	p.red, p.resultsReads, p.queueOnResults = false, 0, 5
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !p.pending {
		t.Fatal("fixture did not queue the unseen rerun during final results")
	}
	if found := openID(); found != warning {
		t.Fatalf("unindexed queued rerun changed warning %q to %q", warning, found)
	}
}

func TestWatchedBranchDropsStatusRecoveredDuringFinalActionsRead(t *testing.T) {
	for _, companion := range []bool{false, true} {
		name := "external only"
		if companion {
			name = "independently red Actions check"
		}
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
				t.Fatal(err)
			}
			p := &terminalBranchReadFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: companion}, recoverOnActions: 4}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			if err := m.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !p.externalRecovered {
				t.Fatal("fixture did not advance external status during the final Actions read")
			}
			var open int
			if err := f.store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open' AND subject=?`, f.home+" develop").Scan(&open); err != nil {
				t.Fatal(err)
			}
			if !companion {
				if open != 0 {
					t.Fatal("recovered external failure opened a warning")
				}
				return
			}
			var failures string
			err := f.store.DB().QueryRow(`SELECT json_extract(value, '$.failed') FROM metadata WHERE key=?`, "instance_health:branch_ci:"+f.home+" develop").Scan(&failures)
			if open != 1 || err != nil || failures != `["real check"]` {
				t.Fatalf("independent red check was not preserved alone: warnings=%d failures=%q err=%v", open, failures, err)
			}
		})
	}
}
