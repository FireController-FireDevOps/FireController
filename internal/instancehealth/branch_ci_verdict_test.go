package instancehealth

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestWatchedBranchVerdictKeepsSameNamedWorkflowJobsDistinct(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	checks := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: now},
		{ID: 2, SuiteID: 20, Name: "test", Status: "completed", Conclusion: "success", CompletedAt: now.Add(time.Minute)},
		{ID: 3, SuiteID: 30, Name: "test", Status: "completed", Conclusion: "failure", CompletedAt: now.Add(2 * time.Minute)},
	}}
	runs := reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{
		{CheckSuiteID: 10, WorkflowID: 100, Event: "push", HeadBranch: "develop"},
		{CheckSuiteID: 20, WorkflowID: 200, Event: "push", HeadBranch: "develop"},
		{CheckSuiteID: 30, WorkflowID: 300, Event: "pull_request", HeadBranch: "develop"},
	}}
	own, workflows, ok := ownChecks(checks, runs, "develop")
	if !ok {
		t.Fatal("ordinary push workflow identity refused")
	}
	got := verdictOf(own, workflows)
	if got.pending || got.checks != 2 || !slices.Equal(got.failed, []string{"test (workflow 100)"}) {
		t.Fatalf("distinct failure hidden: %+v", got)
	}

	checks.Checks = append(checks.Checks, reviewprovider.CICheckRun{ID: 4, SuiteID: 40, Name: "test", Status: "completed", Conclusion: "success", CompletedAt: now.Add(3 * time.Minute)})
	runs.Runs = append(runs.Runs, reviewprovider.ActionsHeadRun{CheckSuiteID: 40, WorkflowID: 100, Event: "push", HeadBranch: "develop"})
	own, workflows, ok = ownChecks(checks, runs, "develop")
	if !ok {
		t.Fatal("ordinary workflow rerun refused")
	}
	got = verdictOf(own, workflows)
	if got.pending || got.checks != 2 || len(got.failed) != 0 {
		t.Fatalf("same workflow rerun failed to replace prior job: %+v", got)
	}
}

func TestWatchedBranchVerdictPrefersCurrentRunAndUntimedCheck(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	checks := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "success", CompletedAt: now},
		{ID: 2, SuiteID: 10, Name: "test", Status: "queued"},
	}}
	old := reviewprovider.ActionsHeadRun{CheckSuiteID: 10, WorkflowID: 100, RunNumber: 10, RunAttempt: 1, Status: "completed"}
	newer := reviewprovider.ActionsHeadRun{CheckSuiteID: 20, WorkflowID: 100, RunNumber: 11, RunAttempt: 1, Status: "completed"}
	got := verdictOf(checks, map[int64]reviewprovider.ActionsHeadRun{10: old})
	if !got.pending || got.checks != 2 || len(got.failed) != 0 {
		t.Fatalf("new pending check was lost: %+v", got)
	}
	checks.Checks[1] = reviewprovider.CICheckRun{ID: 2, SuiteID: 20, Name: "test", Status: "completed", Conclusion: "action_required", CompletedAt: now.Add(-time.Minute)}
	got = verdictOf(checks, map[int64]reviewprovider.ActionsHeadRun{10: old, 20: newer})
	if got.pending || !slices.Equal(got.failed, []string{"test"}) {
		t.Fatalf("older timestamps or action_required misclassified result: %+v", got)
	}
	checks.Checks = checks.Checks[:1]
	newer.Status = "queued"
	got = verdictOf(checks, map[int64]reviewprovider.ActionsHeadRun{10: old, 20: newer})
	if !got.pending || len(got.failed) != 0 {
		t.Fatalf("stale successful check cleared a current pending workflow: %+v", got)
	}
	// A rerun on the same suite is also pending even before its new check is indexed.
	old.RunAttempt = 2
	old.Status = "in_progress"
	got = verdictOf(checks, map[int64]reviewprovider.ActionsHeadRun{10: old})
	if !got.pending {
		t.Fatalf("same-suite rerun could clear warning: %+v", got)
	}
}

type cancellingBranchIterationReader struct {
	BranchCIReader
	cancel context.CancelFunc
	heads  []string
}

func (*cancellingBranchIterationReader) BranchRepository(_ context.Context, repository string) (reviewprovider.Repository, error) {
	ids := map[string]int64{"owner/first": 1, "owner/second": 2}
	return reviewprovider.Repository{ID: ids[repository], FullName: repository}, nil
}

func (r *cancellingBranchIterationReader) BranchHead(_ context.Context, repository, branch string) (string, error) {
	r.heads = append(r.heads, repository+":"+branch)
	r.cancel()
	return strings.Repeat("a", 40), nil
}

func (*cancellingBranchIterationReader) CIResults(ctx context.Context, _, _ string) (reviewprovider.CIResultInventory, error) {
	return reviewprovider.CIResultInventory{}, ctx.Err()
}

func TestWatchedBranchReadOrderDoesNotStarveTail(t *testing.T) {
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects VALUES('first','First',1,'owner/first'),('second','Second',2,'owner/second')`)
	exec(`INSERT INTO project_watched_branches VALUES
		('first','["main","develop"]',1,'synthetic','2026-12-14T10:00:00Z'),
		('second','["trunk"]',1,'synthetic','2026-12-14T10:00:00Z')`)
	reader := &cancellingBranchIterationReader{}
	m := New(store, Config{BranchCI: func(context.Context, string) BranchCIReader { return reader }})
	for _, want := range []string{"owner/first:main", "owner/first:develop", "owner/second:trunk", "owner/first:main"} {
		ctx, cancel := context.WithCancel(t.Context())
		reader.cancel, reader.heads = cancel, nil
		_, err := m.branchCI(ctx)
		cancel()
		if err != nil || !slices.Equal(reader.heads, []string{want}) {
			t.Fatalf("head reads=%v, want exactly %q, err=%v", reader.heads, want, err)
		}
	}
}

func TestWatchedBranchSameWorkflowPreservesDistinctChecksAndStableNotice(t *testing.T) {
	failed := reviewprovider.CICheckRun{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "failure"}
	sameWorkflow := reviewprovider.CICheckRun{ID: 2, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "success"}
	otherWorkflow := reviewprovider.CICheckRun{ID: 3, SuiteID: 20, Name: "test", Status: "completed", Conclusion: "success"}
	runs := map[int64]reviewprovider.ActionsHeadRun{10: {CheckSuiteID: 10, WorkflowID: 100}, 20: {CheckSuiteID: 20, WorkflowID: 200}}
	before := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{failed, sameWorkflow}}, map[int64]reviewprovider.ActionsHeadRun{10: runs[10]})
	after := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{failed, sameWorkflow, otherWorkflow}}, runs)
	if after.pending || after.checks != 3 || len(after.failed) != 1 ||
		!sameBranchFailures(branchState{Failed: before.failed, FailedIDs: before.ids}, branchState{Failed: after.failed, FailedIDs: after.ids}) {
		t.Fatalf("distinct job verdict or stable failure identity lost: before=%+v after=%+v", before, after)
	}
}

type exactBranchAttemptFixture struct {
	BranchCIReader
	t        *testing.T
	observed reviewprovider.ActionsRunObservation
}

func (f exactBranchAttemptFixture) ObserveActionsRunAttempt(_ context.Context, repo string, repoID, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
	f.t.Helper()
	if repo != "owner/repo" || repoID != 1 || runID != 10 || attempt != 2 {
		f.t.Fatalf("wrong exact attempt lookup: %q %d %d %d", repo, repoID, runID, attempt)
	}
	return f.observed, nil
}

func TestWatchedBranchDoesNotUseOldCheckForCompletedRerun(t *testing.T) {
	for _, conclusion := range []string{"failure", "success"} {
		t.Run(conclusion, func(t *testing.T) {
			stale := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
				{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "success"},
			}}
			run := reviewprovider.ActionsHeadRun{
				ID: 10, CheckSuiteID: 10, WorkflowID: 100, RunNumber: 20, RunAttempt: 2,
				RepositoryID: 1, Repository: "owner/repo", HeadSHA: "head", Event: "push",
				Status: "completed", Conclusion: conclusion,
			}
			runs := map[int64]reviewprovider.ActionsHeadRun{10: run}
			p := exactBranchAttemptFixture{t: t, observed: reviewprovider.ActionsRunObservation{Run: run, Jobs: []reviewprovider.ActionsJob{
				{ID: 2, CheckRunID: 2, Name: "test", HeadSHA: "head", Status: "completed", Conclusion: conclusion},
			}}}
			inv, ok := qualifyBranchReruns(t.Context(), p, stale, runs)
			v := verdictOf(inv, runs)
			exactVerdict := conclusion == "failure" && len(v.failed) == 1 && v.failed[0] == "test" ||
				conclusion == "success" && v.passed && len(v.failed) == 0 && !v.pending
			if !ok || v.checks != 1 || !exactVerdict || len(inv.Checks) != 1 || inv.Checks[0].ID != 2 {
				t.Fatalf("exact attempt not used: ok=%t verdict=%+v", ok, v)
			}
			p.observed.Run.RunAttempt = 3
			if _, ok := qualifyBranchReruns(t.Context(), p, stale, runs); ok {
				t.Fatal("moved attempt accepted")
			}
		})
	}
}

func TestChangedBranchWatchRefusesOnlyItsOwnObservations(t *testing.T) {
	old := []core.ProjectBranchWatch{
		{ProjectID: "changed", RepositoryID: 1, Repository: "owner/changed", Branches: []string{"old"}},
		{ProjectID: "stable", RepositoryID: 2, Repository: "owner/stable", Branches: []string{"main"}},
	}
	current := []core.ProjectBranchWatch{
		old[1],
		{ProjectID: "changed", RepositoryID: 1, Repository: "owner/changed", Branches: []string{"new"}},
	}
	f := finding{ok: true, keep: map[string]bool{}, problems: []observation{
		{subject: "changed old"}, {subject: "stable main"},
	}}
	stored := map[string]string{"changed earlier": "previous"}
	upserts := map[string]string{"changed old": "stale", "stable main": "fresh"}
	discardStaleBranchObservations(&f, old, current, stored, upserts, map[string]bool{})
	if !f.ok || len(f.problems) != 1 || f.problems[0].subject != "stable main" ||
		len(upserts) != 1 || upserts["stable main"] != "fresh" || f.keep["stable main"] {
		t.Fatalf("unrelated observation was lost: %+v, %v", f, upserts)
	}
	for _, subject := range []string{"changed old", "changed new", "changed earlier"} {
		if !f.keep[subject] {
			t.Errorf("changed watch subject %q not retained", subject)
		}
	}
}

func TestBranchGreenBaselineRequiresMatchingRepositoryIdentity(t *testing.T) {
	old := branchState{RepositoryID: 1, Green: "old green", Failed: []string{"build"}, FailedIDs: []string{"workflow:1:build"}}
	got := branchStateForRepository(old, 2)
	if got.RepositoryID != 2 || got.Green != "" || len(got.Failed) != 0 || len(got.FailedIDs) != 0 {
		t.Fatalf("old state carried to replacement repository: %+v", got)
	}
	if branchStateForRepository(branchState{Green: "legacy"}, 2).Green != "" {
		t.Fatal("legacy state with no trusted repository was reused")
	}
	if branchStateForRepository(old, 1).Green != old.Green {
		t.Fatal("green baseline lost for the same repository")
	}
	got.Failed, got.FailedIDs = old.Failed, old.FailedIDs
	if sameBranchFailures(old, got) {
		t.Fatal("new repository did not get a distinct red transition")
	}
}

func TestWatchedBranchWorkflowFailureWithoutCheckAndCanceledOnlyDoNotBecomeGreen(t *testing.T) {
	w := reviewprovider.ActionsHeadRun{ID: 1, WorkflowID: 22, CheckSuiteID: 2, Status: "completed", Conclusion: "startup_failure"}
	runs := map[int64]reviewprovider.ActionsHeadRun{w.CheckSuiteID: w}
	v := verdictOf(reviewprovider.CIResultInventory{}, runs)
	if !slices.Equal(v.failed, []string{"workflow 22 (startup_failure)"}) || !slices.Equal(v.ids, []string{"workflow-result:22"}) || v.passed {
		t.Fatalf("workflow startup failure missing: %+v", v)
	}
	w.Conclusion = "cancelled"
	runs[w.CheckSuiteID] = w
	inv := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
		{ID: 3, SuiteID: 2, Name: "compile", Status: "completed", Conclusion: "cancelled"},
	}}
	if v := verdictOf(inv, runs); v.passed || len(v.failed) != 0 {
		t.Fatalf("cancelled-only branch is neither passing nor failed: %+v", v)
	}
	inv.Statuses = []reviewprovider.CICommitStatus{{ID: 4, Context: "verified", State: "success"}}
	if v := verdictOf(inv, runs); !v.passed || !v.pending || len(v.failed) != 0 {
		t.Fatalf("independent success must not clear cancelled workflow: %+v", v)
	}
}

func TestWatchedBranchDistinguishesWhichSameNameJobFailed(t *testing.T) {
	run := reviewprovider.ActionsHeadRun{CheckSuiteID: 10, WorkflowID: 100, Status: "completed"}
	workflows := map[int64]reviewprovider.ActionsHeadRun{10: run}
	makeVerdict := func(a, b string) branchState {
		v := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
			{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: a},
			{ID: 2, SuiteID: 10, Name: "test", Status: "completed", Conclusion: b},
		}}, workflows)
		return branchState{Failed: v.failed, FailedIDs: v.ids}
	}
	first, second := makeVerdict("failure", "success"), makeVerdict("success", "failure")
	if sameBranchFailures(first, second) || !sameBranchFailures(first, makeVerdict("failure", "success")) {
		t.Fatalf("same-name failed check changed: first=%+v second=%+v", first, second)
	}
}

func TestWatchedBranchCancelledWorkflowKeepsKnownRed(t *testing.T) {
	runs := map[int64]reviewprovider.ActionsHeadRun{
		10: {CheckSuiteID: 10, WorkflowID: 100, Status: "completed", Conclusion: "cancelled"},
	}
	checks := []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: "passing job", Status: "completed", Conclusion: "success"},
		{ID: 2, SuiteID: 10, Name: "failed job", Status: "completed", Conclusion: "failure"},
	}
	v := verdictOf(reviewprovider.CIResultInventory{Checks: checks}, runs)
	if !v.pending || !v.passed || !slices.Equal(v.failed, []string{"failed job"}) {
		t.Fatalf("cancelled workflow must retain verified red and block green: %+v", v)
	}
}

func TestWatchedBranchVerdictRetainsOriginalJobIdentityAcrossDiagnosticRead(t *testing.T) {
	const original = "build\u2028linux"
	base := reviewprovider.CICheckRun{
		ID: 1, SuiteID: 10, Name: original, Status: "completed", Conclusion: "failure",
	}
	workflows := map[int64]reviewprovider.ActionsHeadRun{10: {WorkflowID: 100}}
	first := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{base}}, workflows)
	base.ID, base.Name, base.IdentityName = 2, "build linux", original
	next := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{base}}, workflows)
	if len(first.ids) != 1 || !slices.Equal(first.ids, next.ids) ||
		!slices.Equal(first.failed, []string{"build linux"}) || !slices.Equal(first.failed, next.failed) {
		t.Fatal("normalized diagnostic name changed the failure identity or display")
	}
	other := base
	other.ID, other.IdentityName = 3, ""
	distinct := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{base, other}}, workflows)
	if !slices.Equal(distinct.ids, []string{"workflow:100:build linux", "workflow:100:" + original}) ||
		!slices.Equal(distinct.failed, []string{"build linux (workflow 100) [check 2]", "build linux (workflow 100) [check 3]"}) {
		t.Fatalf("distinct provider jobs lost stable IDs or display labels: %+v", distinct)
	}
}

type redConfirmationInventoryFixture struct {
	BranchCIReader
	inventory reviewprovider.ActionsHeadInventory
}

func (r redConfirmationInventoryFixture) ActionsRunsForHead(context.Context, string, int64, string) (reviewprovider.ActionsHeadInventory, error) {
	return r.inventory, nil
}

func TestRedConfirmationKeepsKnownFailureWhenNewWorkflowAppears(t *testing.T) {
	known := reviewprovider.ActionsHeadRun{CheckSuiteID: 1, WorkflowID: 1, Status: "completed", Conclusion: "failure", Event: "push", HeadBranch: "main"}
	queued := reviewprovider.ActionsHeadRun{CheckSuiteID: 2, WorkflowID: 2, Status: "queued", Event: "push", HeadBranch: "main"}
	r := redConfirmationInventoryFixture{inventory: reviewprovider.ActionsHeadInventory{Repository: "owner/repo", RepositoryID: 1, HeadSHA: "head", Runs: []reviewprovider.ActionsHeadRun{known, queued}}}
	inv := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{{ID: 1, SuiteID: 1, Name: "known", Status: "completed", Conclusion: "failure"}}}
	got, runs, changed := confirmRedBranchAttempts(t.Context(), r, "owner/repo", 1, "head", "main",
		map[int64]reviewprovider.ActionsHeadRun{1: known}, inv, map[int64]reviewprovider.ActionsHeadRun{1: known})
	if !changed || len(runs) != 1 || !slices.Equal(verdictOf(got, runs).failed, []string{"known"}) {
		t.Fatalf("new workflow should make evidence incomplete without dropping stable red: %t %+v %+v", changed, got, runs)
	}
}

func TestJoblessSkippedAttemptSettlesWithoutPassing(t *testing.T) {
	for _, conclusion := range []string{"skipped", "success"} {
		t.Run(conclusion, func(t *testing.T) {
			run := reviewprovider.ActionsHeadRun{ID: 10, CheckSuiteID: 10, WorkflowID: 1, RunAttempt: 2, Status: "completed", Conclusion: conclusion, Repository: "owner/repo", RepositoryID: 1}
			r := exactBranchAttemptFixture{t: t, observed: reviewprovider.ActionsRunObservation{Run: run, Jobs: []reviewprovider.ActionsJob{}}}
			runs := map[int64]reviewprovider.ActionsHeadRun{10: run}
			inv, complete := qualifyBranchReruns(t.Context(), r, reviewprovider.CIResultInventory{}, runs)
			v := verdictOf(inv, runs)
			if complete != (conclusion == "skipped") || v.pending == complete || v.passed || len(v.failed) != 0 {
				t.Fatalf("jobless %s complete=%t verdict=%+v", conclusion, complete, v)
			}
		})
	}
}

func TestAmbiguousLongJobLabelsKeepCheckIDInContactBudget(t *testing.T) {
	name := strings.Repeat("界", 48)
	a := reviewprovider.CICheckRun{ID: 6, SuiteID: 1, Name: name, Status: "completed", Conclusion: "failure"}
	b := a
	b.ID = 7
	runs := map[int64]reviewprovider.ActionsHeadRun{1: {WorkflowID: 1}}
	v := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{a, b}}, runs)
	if len(v.failed) != 2 || len([]rune(v.failed[0])) > 48 || len([]rune(v.failed[1])) > 48 ||
		!strings.HasSuffix(v.failed[0], " [check 6]") || !strings.HasSuffix(v.failed[1], " [check 7]") {
		t.Fatalf("contact labels lost distinguishing IDs: %v", v.failed)
	}
}

type lateStatusConfirmationFixture struct {
	BranchCIReader
	inventory reviewprovider.CIResultInventory
}

func (r lateStatusConfirmationFixture) CIResults(context.Context, string, string) (reviewprovider.CIResultInventory, error) {
	return r.inventory, nil
}

func TestRedConfirmationRechecksInitiallyEmptyInventories(t *testing.T) {
	ctx := t.Context()
	for _, pending := range []bool{false, true} {
		actions := redConfirmationInventoryFixture{inventory: reviewprovider.ActionsHeadInventory{Repository: "owner/repo", RepositoryID: 1, HeadSHA: "head"}}
		statuses := lateStatusConfirmationFixture{inventory: reviewprovider.CIResultInventory{Repository: "owner/repo", HeadSHA: "head"}}
		if pending {
			actions.inventory.Runs = []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, WorkflowID: 1, Status: "queued", Event: "push", HeadBranch: "main"}}
			statuses.inventory.Statuses = []reviewprovider.CICommitStatus{{ID: 2, Context: "external", State: "pending"}}
		}
		_, _, attemptsChanged := confirmRedBranchAttempts(ctx, actions, "owner/repo", 1, "head", "main",
			map[int64]reviewprovider.ActionsHeadRun{}, reviewprovider.CIResultInventory{}, nil)
		_, statusesChanged, _ := confirmRedBranchStatuses(ctx, statuses, "owner/repo", "head", reviewprovider.CIResultInventory{}, true)
		if attemptsChanged != pending || statusesChanged != pending {
			t.Fatalf("pending=%t: actions changed=%t statuses changed=%t", pending, attemptsChanged, statusesChanged)
		}
	}
}

func TestLongDuplicateCheckNamesKeepWorkflowInContactLabel(t *testing.T) {
	name := strings.Repeat("界", 48)
	a := reviewprovider.CICheckRun{ID: 1, SuiteID: 1, Name: name, Status: "completed", Conclusion: "failure"}
	b := a
	b.ID, b.SuiteID = 2, 2
	runs := map[int64]reviewprovider.ActionsHeadRun{1: {WorkflowID: 1}, 2: {WorkflowID: 2}}
	v := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{a, b}}, runs)
	if len(v.failed) != 2 || len([]rune(v.failed[0])) != 48 || len([]rune(v.failed[1])) != 48 ||
		!strings.HasSuffix(v.failed[0], " (workflow 1)") || !strings.HasSuffix(v.failed[1], " (workflow 2)") ||
		!slices.Equal(v.ids, []string{"workflow:1:" + name, "workflow:2:" + name}) {
		t.Fatalf("contact labels or stable failure IDs changed incorrectly: %+v", v)
	}
}

func TestDiscardSupersededRedChecksNeverRestoresAnOlderSuite(t *testing.T) {
	for _, status := range []string{"queued", "completed"} {
		t.Run(status, func(t *testing.T) {
			initial := []reviewprovider.CICheckRun{
				{ID: 1, SuiteID: 10, Status: "completed", Conclusion: "failure"},
				{ID: 2, SuiteID: 20, Status: "completed", Conclusion: "failure"},
				{ID: 3, SuiteID: 30, Status: "completed", Conclusion: "failure"},
			}
			replacement := reviewprovider.CICheckRun{ID: 4, SuiteID: 20, Status: status}
			if status == "completed" {
				replacement.Conclusion = "success"
			}
			runs := map[int64]reviewprovider.ActionsHeadRun{10: {CheckSuiteID: 10, WorkflowID: 1, RunNumber: 1}, 20: {CheckSuiteID: 20, WorkflowID: 1, RunNumber: 2}, 30: {CheckSuiteID: 30, WorkflowID: 2}}
			inv := reviewprovider.CIResultInventory{Checks: slices.Clone(initial)}
			got, changed := discardSupersededRedChecks(inv, runs, initial, append(slices.Clone(initial), replacement))
			if !changed || len(got.Checks) != 1 || got.Checks[0].ID != 3 || len(runs) != 1 {
				t.Fatalf("replacement should remove all superseded workflow evidence: %+v %+v", runs, got.Checks)
			}
		})
	}
}

func TestGreenConfirmationRejectsOnlyNewPendingCheckOnSelectedSuite(t *testing.T) {
	initial := []reviewprovider.CICheckRun{{ID: 1, SuiteID: 1, Status: "completed", Conclusion: "success"}}
	runs := map[int64]reviewprovider.ActionsHeadRun{1: {CheckSuiteID: 1, WorkflowID: 1}}
	for _, suite := range []int64{2, 1} {
		reader := lateStatusConfirmationFixture{inventory: reviewprovider.CIResultInventory{
			Repository: "owner/repo", HeadSHA: "head",
			Checks: append(slices.Clone(initial), reviewprovider.CICheckRun{ID: 2, SuiteID: suite, Status: "queued"}),
		}}
		if got := confirmGreenBranchStatuses(t.Context(), reader, "owner/repo", "head", nil, initial, initial, runs); got != (suite != 1) {
			t.Fatalf("pending suite=%d confirmed=%t", suite, got)
		}
	}
}

func TestRedConfirmationRetainsExactRerunWhenIndexCatchesUp(t *testing.T) {
	old := reviewprovider.CICheckRun{ID: 1, SuiteID: 10, Status: "completed", Conclusion: "failure"}
	exact := reviewprovider.CICheckRun{ID: 2, SuiteID: 10, Status: "completed", Conclusion: "failure"}
	runs := map[int64]reviewprovider.ActionsHeadRun{10: {CheckSuiteID: 10, WorkflowID: 5, RunAttempt: 2, Status: "completed"}}
	inv := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{exact}}
	got, changed := discardSupersededRedChecks(inv, runs, []reviewprovider.CICheckRun{old}, []reviewprovider.CICheckRun{old, exact})
	if changed || len(got.Checks) != 1 || got.Checks[0].ID != exact.ID {
		t.Fatal("matching index lost independently qualified rerun failure")
	}
}

func TestGreenConfirmationChecksFirstAttemptResultsOnly(t *testing.T) {
	initial := []reviewprovider.CICheckRun{{ID: 1, SuiteID: 1, Status: "completed", Conclusion: "success"}}
	for _, result := range []string{"failure", "stale", "success"} {
		for _, attempt := range []int64{1, 2} {
			runs := map[int64]reviewprovider.ActionsHeadRun{1: {CheckSuiteID: 1, WorkflowID: 1, RunAttempt: attempt}}
			reader := lateStatusConfirmationFixture{inventory: reviewprovider.CIResultInventory{
				Repository: "owner/repo", HeadSHA: "head",
				Checks: append(slices.Clone(initial), reviewprovider.CICheckRun{ID: 2, SuiteID: 1, Status: "completed", Conclusion: result}),
			}}
			want := attempt == 2 || result == "success"
			if got := confirmGreenBranchStatuses(t.Context(), reader, "owner/repo", "head", nil, initial, initial, runs); got != want {
				t.Fatalf("attempt %d result %s: confirmed=%t want %t", attempt, result, got, want)
			}
		}
	}
}

func TestRedConfirmationIgnoresChangesInSupersededSuite(t *testing.T) {
	old := reviewprovider.CICheckRun{ID: 1, SuiteID: 10, Status: "completed", Conclusion: "failure"}
	current := reviewprovider.CICheckRun{ID: 2, SuiteID: 20, Status: "completed", Conclusion: "failure"}
	currentRuns := map[int64]reviewprovider.ActionsHeadRun{
		10: {CheckSuiteID: 10, WorkflowID: 1, RunNumber: 1},
		20: {CheckSuiteID: 20, WorkflowID: 1, RunNumber: 2},
	}
	initial := []reviewprovider.CICheckRun{old, current}
	late := append(slices.Clone(initial), reviewprovider.CICheckRun{ID: 3, SuiteID: 10, Status: "completed", Conclusion: "success"})
	inv := reviewprovider.CIResultInventory{Checks: slices.Clone(initial)}
	got, changed := discardSupersededRedChecks(inv, currentRuns, initial, late)
	if changed || len(verdictOf(got, currentRuns).failed) != 1 {
		t.Fatal("older suite update suppressed the current failure")
	}
}

func TestGreenConfirmationNeedsCurrentPassButCanUseAnotherPassingCheck(t *testing.T) {
	initial := []reviewprovider.CICheckRun{{ID: 1, SuiteID: 1, Status: "completed", Conclusion: "success"}}
	runs := map[int64]reviewprovider.ActionsHeadRun{1: {CheckSuiteID: 1, WorkflowID: 1, RunAttempt: 1}}
	for _, otherPass := range []bool{false, true} {
		checks := []reviewprovider.CICheckRun{{ID: 1, SuiteID: 1, Status: "completed", Conclusion: "cancelled"}}
		if otherPass {
			checks = append(checks, reviewprovider.CICheckRun{ID: 2, SuiteID: 1, Status: "completed", Conclusion: "success"})
		}
		reader := lateStatusConfirmationFixture{inventory: reviewprovider.CIResultInventory{Repository: "owner/repo", HeadSHA: "head", Checks: checks}}
		if got := confirmGreenBranchStatuses(t.Context(), reader, "owner/repo", "head", nil, initial, initial, runs); got != otherPass {
			t.Fatalf("another current check passes=%t, confirmed=%t", otherPass, got)
		}
	}
}

func TestRedConfirmationKeepsExactRerunWhileIndexIsStable(t *testing.T) {
	indexed := reviewprovider.CICheckRun{ID: 27, SuiteID: 10, Status: "in_progress"}
	exact := reviewprovider.CICheckRun{ID: 27, SuiteID: 10, Status: "completed", Conclusion: "failure"}
	runs := map[int64]reviewprovider.ActionsHeadRun{10: {CheckSuiteID: 10, WorkflowID: 5, RunAttempt: 2, Status: "completed"}}
	inv := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{exact}}
	got, changed := discardSupersededRedChecks(inv, runs, []reviewprovider.CICheckRun{indexed}, []reviewprovider.CICheckRun{indexed})
	if changed || len(got.Checks) != 1 || got.Checks[0] != exact {
		t.Fatal("unchanged stale index removed exact rerun result")
	}
}

func TestGreenConfirmationChecksFreshResultForExactRerun(t *testing.T) {
	indexed := reviewprovider.CICheckRun{ID: 27, SuiteID: 10, Status: "in_progress"}
	exact := reviewprovider.CICheckRun{ID: 27, SuiteID: 10, Status: "completed", Conclusion: "success"}
	stale := reviewprovider.CICheckRun{ID: 27, SuiteID: 10, Status: "completed", Conclusion: "stale"}
	runs := map[int64]reviewprovider.ActionsHeadRun{10: {CheckSuiteID: 10, WorkflowID: 5, RunAttempt: 2, Status: "completed"}}
	for _, candidate := range []struct {
		result reviewprovider.CICheckRun
		want   bool
	}{{indexed, true}, {exact, true}, {stale, false}} {
		reader := lateStatusConfirmationFixture{inventory: reviewprovider.CIResultInventory{
			Repository: "owner/repo", HeadSHA: "head", Checks: []reviewprovider.CICheckRun{candidate.result},
		}}
		if got := confirmGreenBranchStatuses(t.Context(), reader, "owner/repo", "head", nil, []reviewprovider.CICheckRun{indexed}, []reviewprovider.CICheckRun{exact}, runs); got != candidate.want {
			t.Fatalf("current same-job result %v: recovery=%t, want %t", candidate.result, got, candidate.want)
		}
	}
}

func TestRedConfirmationDropsMissingFirstAttemptFailureOnlyOnSuccessfulInventory(t *testing.T) {
	a := reviewprovider.CICheckRun{ID: 17, SuiteID: 10, Status: "completed", Conclusion: "failure"}
	b := reviewprovider.CICheckRun{ID: 27, SuiteID: 20, Status: "completed", Conclusion: "failure"}
	initial := []reviewprovider.CICheckRun{a, b}
	for _, tc := range []struct {
		name    string
		final   []reviewprovider.CICheckRun
		want    []reviewprovider.CICheckRun
		changed bool
	}{
		{"unavailable", nil, initial, false},
		{"missing", []reviewprovider.CICheckRun{b}, []reviewprovider.CICheckRun{b}, true},
		{"empty", []reviewprovider.CICheckRun{}, nil, true},
		{"same", initial, initial, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := map[int64]reviewprovider.ActionsHeadRun{
				10: {CheckSuiteID: 10, WorkflowID: 1, RunAttempt: 1},
				20: {CheckSuiteID: 20, WorkflowID: 2, RunAttempt: 1},
			}
			inv := reviewprovider.CIResultInventory{Checks: slices.Clone(initial)}
			got, changed := discardSupersededRedChecks(inv, runs, initial, tc.final)
			if changed != tc.changed || !slices.Equal(got.Checks, tc.want) {
				t.Fatalf("changed=%t, current failures=%v; want %t %v", changed, got.Checks, tc.changed, tc.want)
			}
		})
	}
}

func TestLongDifferentCheckNamesRemainDistinctInContactNotice(t *testing.T) {
	prefix := strings.Repeat("x", 48)
	a := reviewprovider.CICheckRun{ID: 17, SuiteID: 10, Name: prefix + " Linux", Status: "completed", Conclusion: "failure"}
	b := reviewprovider.CICheckRun{ID: 27, SuiteID: 10, Name: prefix + " macOS", Status: "completed", Conclusion: "failure"}
	runs := map[int64]reviewprovider.ActionsHeadRun{10: {CheckSuiteID: 10, WorkflowID: 1}}
	verdict := verdictOf(reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{a, b}}, runs)
	if len(verdict.failed) != 2 || !strings.HasSuffix(verdict.failed[0], " [check 17]") ||
		!strings.HasSuffix(verdict.failed[1], " [check 27]") ||
		!slices.Equal(verdict.ids, []string{"workflow:1:" + prefix + " Linux", "workflow:1:" + prefix + " macOS"}) {
		t.Fatalf("display labels or stable failure IDs changed incorrectly: %v %v", verdict.failed, verdict.ids)
	}
}

func TestLongCommitStatusesKeepDistinctContactLabels(t *testing.T) {
	prefix := strings.Repeat("a", 58)
	inv := reviewprovider.CIResultInventory{Statuses: []reviewprovider.CICommitStatus{
		{ID: 1, Context: prefix + "-one", State: "failure"},
		{ID: 2, Context: prefix + "-two", State: "failure"},
	}}
	v := verdictOf(inv, nil)
	if len(v.failed) != 2 || len(v.ids) != 2 || v.ids[0] == v.ids[1] ||
		branchContactLabel(v.failed[0], "") == branchContactLabel(v.failed[1], "") {
		t.Fatalf("distinct commit statuses lost their contact labels: %+v", v)
	}
}

func TestFinalBranchContactLabelsReserveUniqueDescriptions(t *testing.T) {
	for _, facts := range [][]branchFailureFact{
		{{ID: "workflow:1", Label: "Compiler [check 42]"}, {ID: "status:compiler", Label: "Compiler [check 42]"}, {ID: "status:qa", Label: "Compiler [check 42] [failure 1]"}},
		{{ID: "status:qa", Label: "Compiler [check 42] [failure 1]"}, {ID: "status:compiler", Label: "Compiler [check 42]"}, {ID: "workflow:1", Label: "Compiler [check 42]"}},
	} {
		disambiguateBranchContactLabels(facts)
		for _, fact := range facts {
			want := map[string]string{
				"status:compiler": "Compiler [check 42]",
				"status:qa":       "Compiler [check 42] [failure 1]",
				"workflow:1":      "Compiler [check 42] [failure 2]",
			}[fact.ID]
			if fact.Label != want {
				t.Errorf("label for %s = %q; want %q", fact.ID, fact.Label, want)
			}
		}
	}
}

func TestBranchContactFallbackReservesTrimmedLabel(t *testing.T) {
	prefix := strings.Repeat("a", 35)
	label := prefix + " job"
	existing := prefix + " [failure 1]"
	facts := []branchFailureFact{{ID: "a", Label: label}, {ID: "b", Label: label}, {ID: "c", Label: existing}}
	disambiguateBranchContactLabels(facts)
	if facts[0].Label != label || facts[1].Label != prefix+" [failure 2]" || facts[2].Label != existing {
		t.Fatalf("normalized fallback overlaps a reserved label: %+v", facts)
	}
}

func TestWatchedBranchQualifiesExactRerunAlongsideAnotherUnattributedSuite(t *testing.T) {
	run := reviewprovider.ActionsHeadRun{
		ID: 10, CheckSuiteID: 10, RunNumber: 20, RunAttempt: 2,
		RepositoryID: 1, Repository: "owner/repo", HeadSHA: "head", Event: "push",
		Status: "completed", Conclusion: "success",
	}
	sibling := run
	sibling.ID, sibling.CheckSuiteID, sibling.RunNumber, sibling.RunAttempt = 20, 20, 21, 1
	p := exactBranchAttemptFixture{t: t, observed: reviewprovider.ActionsRunObservation{Run: run, Jobs: []reviewprovider.ActionsJob{
		{ID: 2, CheckRunID: 2, Name: "test", HeadSHA: "head", Status: "completed", Conclusion: "success"},
	}}}
	stale := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: "test", Status: "completed", Conclusion: "success"},
		{ID: 3, SuiteID: 20, Name: "build", Status: "completed", Conclusion: "success"},
	}}
	got, ok := qualifyBranchReruns(t.Context(), p, stale, map[int64]reviewprovider.ActionsHeadRun{10: run, 20: sibling})
	if !ok || len(got.Checks) != 2 || !slices.ContainsFunc(got.Checks, func(c reviewprovider.CICheckRun) bool { return c.SuiteID == 10 && c.ID == 2 }) ||
		!slices.ContainsFunc(got.Checks, func(c reviewprovider.CICheckRun) bool { return c.SuiteID == 20 && c.ID == 3 }) {
		t.Fatalf("exact rerun and current sibling must both qualify: %+v, complete = %v", got.Checks, ok)
	}
}

func TestSameAttemptCheckReplacementKeepsDistinctNoticeIdentity(t *testing.T) {
	const logical = "workflow:100:test"
	check := func(id, attempt int64, logicalID, label string) branchVerdict {
		return branchVerdict{ids: []string{logicalID}, failed: []string{label}, facts: []branchFailureFact{
			{ID: logicalID, Label: label, CheckID: id, RunID: 50, RunAttempt: attempt},
		}}
	}
	first := withBranchFailureVerdict(branchState{}, check(17, 1, logical, "test"))
	same := withBranchFailureVerdict(first, check(17, 1, "ambiguous-check:17:"+logical, "test [check 17]"))
	if !sameBranchFailures(first, same) {
		t.Fatal("a display label change replaced the same check")
	}
	replacement := withBranchFailureVerdict(same, check(27, 1, logical, "test"))
	if sameBranchFailures(same, replacement) || replacement.FailureFacts[0].CheckID != 27 {
		t.Fatalf("different check inherited the existing notice: %+v", replacement.FailureFacts)
	}
	rerun := withBranchFailureVerdict(first, check(27, 2, logical, "test"))
	if !sameBranchFailures(first, rerun) {
		t.Fatal("ordinary rerun of an unambiguous logical check changed its notice identity")
	}
}

func TestPartialRerunAdvancesLogicalCheckIdentityWithoutDuplicateNotice(t *testing.T) {
	const logical = "workflow:100:test"
	makeVerdict := func(check, attempt int64, pending bool) branchVerdict {
		return branchVerdict{pending: pending, ids: []string{logical}, failed: []string{"test"},
			facts: []branchFailureFact{{ID: logical, Label: "test", CheckID: check, RunID: 50, RunAttempt: attempt}}}
	}
	first := withBranchFailureVerdict(branchState{}, makeVerdict(17, 1, false))
	advanced := withBranchFailureVerdict(first, makeVerdict(27, 2, true))
	if !sameBranchFailures(first, advanced) || first.FailureFacts[0].CheckID != 17 ||
		advanced.FailureFacts[0].CheckID != 27 || advanced.FailureFacts[0].RunAttempt != 2 {
		t.Fatalf("partial attempt refresh must update only exact metadata: before=%+v after=%+v", first, advanced)
	}
	older := withBranchFailureVerdict(advanced, makeVerdict(17, 1, true))
	if !slices.Equal(advanced.FailureFacts, older.FailureFacts) {
		t.Fatalf("partial evidence moved exact metadata backward: %+v", older)
	}
	peer := withBranchFailureVerdict(advanced, makeVerdict(28, 2, true))
	want := []string{"ambiguous-check:28:" + logical, logical}
	if !slices.Equal(peer.FailedIDs, want) {
		t.Fatalf("second check on the newer attempt requires its own notice identity: %+v", peer)
	}
}

type updatedFirstAttemptFixture struct {
	redConfirmationInventoryFixture
	results reviewprovider.CIResultInventory
	reads   int
}

func (r *updatedFirstAttemptFixture) CIResults(context.Context, string, string) (reviewprovider.CIResultInventory, error) {
	r.reads++
	return r.results, nil
}

func TestRedConfirmationOnlyRetainsExactFirstAttemptFailureAfterVersionChange(t *testing.T) {
	now := time.Now()
	run := reviewprovider.ActionsHeadRun{ID: 10, CheckSuiteID: 1, WorkflowID: 1, RunAttempt: 1,
		Status: "in_progress", Event: "push", HeadBranch: "main", UpdatedAt: now}
	red := reviewprovider.CICheckRun{ID: 1, SuiteID: 1, Name: "known", Status: "completed", Conclusion: "failure"}
	sibling := reviewprovider.CICheckRun{ID: 2, SuiteID: 1, Name: "sibling", Status: "in_progress"}
	for _, mode := range []string{"exact", "different check", "attempt changed"} {
		t.Run(mode, func(t *testing.T) {
			current := run
			current.UpdatedAt = now.Add(time.Second)
			confirmed := red
			if mode == "different check" {
				confirmed.ID++
			}
			if mode == "attempt changed" {
				current.RunAttempt++
			}
			r := &updatedFirstAttemptFixture{
				redConfirmationInventoryFixture: redConfirmationInventoryFixture{inventory: reviewprovider.ActionsHeadInventory{
					Repository: "owner/repo", RepositoryID: 1, HeadSHA: "head", Runs: []reviewprovider.ActionsHeadRun{current},
				}},
				results: reviewprovider.CIResultInventory{Repository: "owner/repo", HeadSHA: "head", Checks: []reviewprovider.CICheckRun{confirmed}},
			}
			inv := reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{red, sibling}}
			got, runs, changed := confirmRedBranchAttempts(t.Context(), r, "owner/repo", 1, "head", "main",
				map[int64]reviewprovider.ActionsHeadRun{1: run}, inv, map[int64]reviewprovider.ActionsHeadRun{1: run})
			if !changed {
				t.Fatal("workflow timestamp or attempt movement must leave an incomplete observation")
			}
			if mode == "exact" {
				gotVerdict := verdictOf(got, runs)
				if r.reads != 1 || len(got.Checks) != 1 || got.Checks[0] != red || !gotVerdict.pending ||
					!slices.Equal(gotVerdict.failed, []string{"known"}) {
					t.Fatalf("expected only the freshly confirmed failure while pending, got %+v, %+v", got, gotVerdict)
				}
			} else if len(got.Checks) != 0 || len(runs) != 0 || (mode == "attempt changed" && r.reads != 0) {
				t.Fatalf("obsolete rows must not survive: checks=%+v runs=%+v reads=%d", got.Checks, runs, r.reads)
			}
		})
	}
}

func TestChangedBranchNoticePrioritizesNewExactFailureWithoutReorderingState(t *testing.T) {
	prior := branchState{FailedIDs: []string{"A", "B", "C"}, Failed: []string{"A", "B", "C"}}
	exact := branchVerdict{ids: []string{"A", "B", "D"}, failed: []string{"A", "B", "D"},
		facts: []branchFailureFact{{ID: "A", Label: "A"}, {ID: "B", Label: "B"}, {ID: "D", Label: "D"}}}
	if got := prioritizeBranchNoticeLabels(prior, exact); !slices.Equal(got, []string{"D", "A", "B"}) {
		t.Fatalf("new exact failure omitted from the first two labels: %v", got)
	}
	if !slices.Equal(exact.ids, []string{"A", "B", "D"}) || !slices.Equal(exact.failed, []string{"A", "B", "D"}) {
		t.Fatalf("canonical sets must be unchanged: %+v", exact)
	}
	if got := prioritizeBranchNoticeLabels(branchState{}, exact); !slices.Equal(got, exact.failed) {
		t.Fatalf("initial notice must remain in normal order: %v", got)
	}
}
