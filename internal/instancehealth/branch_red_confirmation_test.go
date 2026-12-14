package instancehealth_test

import (
	"context"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/instancehealth"
	"github.com/benhook1013/FireController/internal/reviewprovider"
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
	if f.reads > 1 {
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
			if p.reads != 2 {
				t.Fatalf("attempt inventory reads=%d, want 2", p.reads)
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
}
