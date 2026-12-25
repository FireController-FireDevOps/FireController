package instancehealth

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type boundedSweepReader struct {
	BranchCIReader
	revision int64
	runs     map[int64]reviewprovider.ActionsHeadRun
	reads    int
	stop     context.CancelFunc
}

func (r *boundedSweepReader) BranchSourceAuthority() (string, int64) {
	return "synthetic-source", r.revision
}

func (r *boundedSweepReader) ObserveActionsRunAttempt(_ context.Context, repository string, repositoryID, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
	r.reads++
	run, ok := r.runs[runID]
	if !ok || run.Repository != repository || run.RepositoryID != repositoryID || run.RunAttempt != attempt {
		return reviewprovider.ActionsRunObservation{}, fmt.Errorf("unexpected fixture selector: repository=%q id=%d run=%d attempt=%d", repository, repositoryID, runID, attempt)
	}
	if r.stop != nil {
		r.stop()
	}
	jobConclusion := "success"
	if run.Conclusion == "skipped" {
		return reviewprovider.ActionsRunObservation{Run: run, Jobs: []reviewprovider.ActionsJob{}}, nil
	}
	return reviewprovider.ActionsRunObservation{Run: run, Jobs: []reviewprovider.ActionsJob{
		{CheckRunID: runID, HeadSHA: run.HeadSHA, Name: "build", Status: "completed", Conclusion: jobConclusion},
	}}, nil
}

func TestBranchAttemptWitnessesContinueExactBoundedSweepAcrossPolls(t *testing.T) {
	p := &boundedSweepReader{revision: 1, runs: make(map[int64]reviewprovider.ActionsHeadRun)}
	for i := int64(1); i <= 3; i++ {
		p.runs[i] = reviewprovider.ActionsHeadRun{
			ID: i, CheckSuiteID: i, WorkflowID: i, RunNumber: 1, RunAttempt: 2, RepositoryID: 5,
			Repository: "example/repo", HeadSHA: "head", HeadBranch: "develop", Event: "push", Status: "completed", Conclusion: "success", UpdatedAt: time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC),
		}
	}
	for i, conclusion := range map[int64]string{2: "neutral", 3: "skipped"} {
		run := p.runs[i]
		run.Conclusion = conclusion
		p.runs[i] = run
	}
	m := &Monitor{}
	check := func(want bool) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p.stop = cancel // only the first missing exact read fits this poll
		workflows := make(map[int64]reviewprovider.ActionsHeadRun)
		for _, run := range p.runs {
			workflows[run.CheckSuiteID] = run
		}
		get, keep := m.branchAttemptWitnesses(p, "project/develop", "example/repo")
		got, complete := qualifyBranchRerunsWithWitnesses(ctx, p, reviewprovider.CIResultInventory{}, workflows, get, keep)
		if complete != want || want && (len(got.Checks) != 2 || !verdictOf(got, workflows).passed) {
			t.Fatalf("complete=%t, checks=%d, want complete=%t", complete, len(got.Checks), want)
		}
	}
	check(false)
	check(false)
	check(true)
	check(true)
	if p.reads != 3 {
		t.Fatalf("exact reads=%d, want one per unchanged attempt", p.reads)
	}
	beforeRenewal := time.Now().Add(-branchWitnessTTL / 2)
	for k, entry := range m.branchWitnesses.values {
		entry.recorded = beforeRenewal
		m.branchWitnesses.values[k] = entry
	}
	check(true)
	for _, entry := range m.branchWitnesses.values {
		if !entry.recorded.After(beforeRenewal) {
			t.Fatal("fresh exact inventory match did not renew progress")
		}
	}
	if p.reads != 3 || len(m.branchWitnesses.values) != 3 || m.branchWitnesses.jobs != 2 {
		t.Fatal("renewal must not issue more exact reads or increase cache usage")
	}
	for _, noPass := range []reviewprovider.ActionsHeadRun{p.runs[2], p.runs[3]} {
		if verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
			{ID: noPass.ID, SuiteID: noPass.CheckSuiteID, Status: "completed", Conclusion: "success"},
		}}, map[int64]reviewprovider.ActionsHeadRun{noPass.CheckSuiteID: noPass}).passed {
			t.Fatalf("%s attempt supplied the passing result", noPass.Conclusion)
		}
	}
	// Same SHA and same attempt ordinal are insufficient if inventory moved.
	run := p.runs[1]
	run.UpdatedAt = run.UpdatedAt.Add(time.Second)
	p.runs[1] = run
	check(true)
	if p.reads != 4 {
		t.Fatalf("moved attempt did not require fresh jobs: reads=%d", p.reads)
	}
	p.revision++
	check(false)
	if p.reads != 5 {
		t.Fatalf("source revision change did not reset acquisition: reads=%d", p.reads)
	}
	for k, entry := range m.branchWitnesses.values {
		entry.recorded = time.Now().Add(-branchWitnessTTL)
		m.branchWitnesses.values[k] = entry
	}
	check(false)
	if p.reads != 6 {
		t.Fatalf("expired witnesses were reused: reads=%d", p.reads)
	}
}

func TestWatchedBranchVerdictKeepsStaleEvidenceUnqualified(t *testing.T) {
	for _, tc := range []struct{ workflow, check string }{
		{"stale", "stale"}, {"stale", "success"}, {"success", "stale"},
		{"neutral", "neutral"}, {"skipped", "skipped"},
	} {
		run := reviewprovider.ActionsHeadRun{ID: 1, CheckSuiteID: 1, WorkflowID: 1, Status: "completed", Conclusion: tc.workflow}
		inv := reviewprovider.CIResultInventory{
			Checks:   []reviewprovider.CICheckRun{{ID: 1, SuiteID: 1, Name: "build", Status: "completed", Conclusion: tc.check}},
			Statuses: []reviewprovider.CICommitStatus{{ID: 2, Context: "external", State: "success"}},
		}
		got := verdictOf(inv, map[int64]reviewprovider.ActionsHeadRun{1: run})
		if !got.passed || len(got.failed) != 0 || got.pending != (tc.workflow == "stale" || tc.check == "stale") {
			t.Fatalf("workflow=%s check=%s unexpected verdict: %+v", tc.workflow, tc.check, got)
		}
	}
}

func TestBranchAttemptJobsPairWithInventoryTimestampWhenPresent(t *testing.T) {
	current := reviewprovider.ActionsHeadRun{
		ID: 1, CheckSuiteID: 1, WorkflowID: 1, RunNumber: 3, RunAttempt: 2, RepositoryID: 5,
		Repository: "example/repo", HeadSHA: "head", HeadBranch: "develop", Event: "push", Status: "completed",
		Conclusion: "success", UpdatedAt: time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC),
	}
	p := &boundedSweepReader{runs: map[int64]reviewprovider.ActionsHeadRun{current.ID: current}}
	for _, tc := range []struct {
		name          string
		inventoryTime time.Time
		wantComplete  bool
	}{
		{"same observation", current.UpdatedAt, true},
		{"inventory lags exact observation", current.UpdatedAt.Add(-time.Second), false},
		{"optional timestamp absent", time.Time{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := current
			run.UpdatedAt = tc.inventoryTime
			inv, complete := qualifyBranchReruns(t.Context(), p, reviewprovider.CIResultInventory{},
				map[int64]reviewprovider.ActionsHeadRun{run.CheckSuiteID: run})
			if complete != tc.wantComplete || (len(inv.Checks) == 1) != tc.wantComplete {
				t.Fatalf("complete=%t checks=%d, want qualified=%t", complete, len(inv.Checks), tc.wantComplete)
			}
		})
	}
}
