package instancehealth_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// The synthetic timings count work without sleeping. Make the companion
// workflow inconclusive so only independently attributable evidence decides red.
type branchConfirmationTiming struct {
	*cumulativeBranchBudget
	companionRerun bool
	headReads      int
	ciReads        int
}

func (r *branchConfirmationTiming) BranchHead(ctx context.Context, repository, branch string) (string, error) {
	r.headReads++
	return r.cumulativeBranchBudget.BranchHead(ctx, repository, branch)
}

func (r *branchConfirmationTiming) CIResults(ctx context.Context, repository, head string) (reviewprovider.CIResultInventory, error) {
	r.ciReads++
	return r.cumulativeBranchBudget.CIResults(ctx, repository, head)
}

func (r *branchConfirmationTiming) ActionsRunsForHead(ctx context.Context, repository string, repositoryID int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	row, err := r.cumulativeBranchBudget.ActionsRunsForHead(ctx, repository, repositoryID, head)
	if err == nil && r.companionRerun {
		row.Runs[0].RunAttempt = 2
		row.Runs[1].Conclusion = "failure"
	}
	return row, err
}

func TestWatchedBranchCIConfirmsIndependentStatusWithinSingleBranchBudget(t *testing.T) {
	f := setup(t)
	f.route()
	const branch = "develop"
	project := f.create("/api/v1/projects", map[string]any{"name": "Game", "repository": "example/game", "watched_branches": []string{branch}})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", project); err != nil {
		t.Fatal(err)
	}

	head := strings.Repeat("a", 40)
	now := time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC)
	status := reviewprovider.CICommitStatus{ID: 2, Context: "Independent verification", State: "failure", UpdatedAt: now.Add(-time.Minute)}
	pushFailure := checkRun(3, "First-attempt verification", "completed", "failure", now)
	pushFailure.SuiteID = 2
	fixture := &fakeBranches{
		heads: map[string]string{branch: head},
		results: map[string]reviewprovider.CIResultInventory{
			head: {
				Checks:   []reviewprovider.CICheckRun{checkRun(1, "Companion workflow", "completed", "success", now), pushFailure},
				Statuses: []reviewprovider.CICommitStatus{status},
			},
		},
		runs: map[string]reviewprovider.ActionsHeadInventory{
			head: {Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, Event: "push"}, {CheckSuiteID: 2, Event: "push"}}},
		},
	}
	reader := &branchConfirmationTiming{
		cumulativeBranchBudget: &cumulativeBranchBudget{fakeBranches: fixture, limit: 35 * time.Second},
		companionRerun:         true,
	}
	m := instancehealth.New(f.store, instancehealth.Config{
		DataDir: f.dir,
		Now:     func() time.Time { return now },
		LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			return backuphealth.LocalRecord{}, nil
		},
		BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader },
	})
	open := func() (int, string) {
		t.Helper()
		var count int
		var detail string
		if err := f.store.DB().QueryRow(
			"SELECT count(*), coalesce(max(detail), '') FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'",
			project+" "+branch,
		).Scan(&count, &detail); err != nil {
			t.Fatal(err)
		}
		return count, detail
	}
	checkReads := func() {
		t.Helper()
		if reader.headReads != 2 || reader.ciReads != 1 || reader.actionsCalls[head] != 1 ||
			reader.lateRefusal != "" || reader.spent > reader.limit {
			t.Fatalf("expected a bound CI inventory, Actions inventory and late head read: head=%d ci=%d actions=%d refused=%q spent=%v",
				reader.headReads, reader.ciReads, reader.actionsCalls[head], reader.lateRefusal, reader.spent)
		}
	}
	_ = m.Check(t.Context())
	if count, detail := open(); count != 1 || !strings.Contains(detail, status.Context) ||
		!strings.Contains(detail, pushFailure.Name) || strings.Contains(detail, "Companion workflow") {
		t.Fatalf("expected only independently established failures, got %d %q", count, detail)
	}
	checkReads()

	// Candidate green from a status still needs exact Actions inventory; an
	// empty successful inventory is different from incomplete Actions evidence.
	reader.headReads, reader.ciReads, reader.actionsCalls[head], reader.spent = 0, 0, 0, 0
	reader.companionRerun = false
	status.State = "success"
	fixture.results[head] = reviewprovider.CIResultInventory{Statuses: []reviewprovider.CICommitStatus{status}}
	fixture.runs[head] = reviewprovider.ActionsHeadInventory{}
	_ = m.Check(t.Context())
	if count, _ := open(); count != 0 {
		t.Fatal("stable independently verified green status did not close the warning")
	}
	checkReads()
}
