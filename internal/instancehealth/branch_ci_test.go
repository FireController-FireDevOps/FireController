package instancehealth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type branchFixture struct {
	head               string
	name               string
	red                bool
	pending            bool
	moved              bool
	readHeads          int
	checkless          bool
	workflowConclusion string
	repositoryID       int64
	statusOnly         bool
	pendingStatus      bool
	passingCompanion   bool
	queueOnHeadRead    int
}

func (f *branchFixture) BranchRepository(_ context.Context, repository string) (reviewprovider.Repository, error) {
	id := f.repositoryID
	if id == 0 {
		id = map[string]int64{"example/home": 101, "example/other": 102}[repository]
	}
	return reviewprovider.Repository{ID: id, FullName: repository}, nil
}

func (f *branchFixture) BranchHead(context.Context, string, string) (string, error) {
	f.readHeads++
	if f.queueOnHeadRead == f.readHeads {
		f.pending = true
	}
	if f.moved && f.readHeads%2 == 0 {
		return strings.Repeat("b", 40), nil
	}
	return f.head, nil
}
func (f *branchFixture) CIResults(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	if f.statusOnly {
		return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head, Statuses: []reviewprovider.CICommitStatus{
			{ID: 1, Context: "external check", State: "success"},
		}}, nil
	}
	if f.checkless {
		return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head}, nil
	}
	name := f.name
	if name == "" {
		name = "real check"
	}
	result := "success"
	if f.red {
		result = "failure"
	}
	if f.workflowConclusion == "cancelled" {
		result = "cancelled"
	}
	inv := reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head, Checks: []reviewprovider.CICheckRun{
		{ID: 1, SuiteID: 10, Name: name, Status: "completed", Conclusion: result},
		{ID: 2, SuiteID: 20, Name: "PR check", Status: "completed", Conclusion: "failure"},
		{ID: 3, SuiteID: 30, Name: "other branch check", Status: "completed", Conclusion: "failure"},
	}}
	if f.pendingStatus {
		inv.Statuses = []reviewprovider.CICommitStatus{{ID: 8, Context: "auxiliary", State: "pending"}}
	}
	if f.passingCompanion {
		inv.Checks = append(inv.Checks, reviewprovider.CICheckRun{ID: 4, SuiteID: 10, Name: name, Status: "completed", Conclusion: "success"})
	}
	return inv, nil
}
func (f *branchFixture) ActionsRunsForHead(_ context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	if f.statusOnly {
		return reviewprovider.ActionsHeadInventory{Repository: repo, RepositoryID: id, HeadSHA: head, Runs: []reviewprovider.ActionsHeadRun{}}, nil
	}
	status := "completed"
	if f.pending {
		status = "queued"
	}
	return reviewprovider.ActionsHeadInventory{Repository: repo, RepositoryID: id, HeadSHA: head, Runs: []reviewprovider.ActionsHeadRun{
		{CheckSuiteID: 10, WorkflowID: 100, RunNumber: 10, RunAttempt: 1, Status: status, Conclusion: f.workflowConclusion, Event: "push", HeadBranch: "develop"},
		{CheckSuiteID: 20, Event: "pull_request", HeadBranch: "develop"},
		{CheckSuiteID: 30, Event: "push", HeadBranch: "other"},
	}}, nil
}

func TestWatchedBranchContactFeedUsesExactOwnPushAndNotifiesOnce(t *testing.T) {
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
	provider := &branchFixture{head: strings.Repeat("a", 40)}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time { return now }, BranchCI: func(_ context.Context, project string) instancehealth.BranchCIReader {
		if project != f.home {
			t.Errorf("unexpected project %s", project)
		}
		return provider
	}})
	check := func(wantNotices int, wantState string) {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=? AND origin_kind='controller' AND body LIKE 'Branch develop is red%'`, f.home, f.observer).Scan(&count); err != nil || count != wantNotices {
			t.Fatalf("contact messages=%d want=%d err=%v", count, wantNotices, err)
		}
		if count > 0 {
			var own int
			if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=? AND origin_kind='controller' AND body LIKE 'Branch develop is red%real check.%' AND body NOT LIKE '%PR check%' AND body NOT LIKE '%other branch check%'`, f.home, f.observer).Scan(&own); err != nil || own != count {
				t.Fatalf("own branch notices=%d total=%d err=%v", own, count, err)
			}
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.State == wantState {
				return
			}
		}
		if wantState != "" {
			t.Fatalf("no branch issue in state %s", wantState)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" {
				t.Fatal("unexpected branch issue", issue)
			}
		}
	}
	check(0, "")
	provider.red = true
	check(1, "open")
	check(1, "open")
	provider.red = false
	provider.pending = true
	check(1, "open")
	provider.pending = false
	provider.moved = true
	check(1, "open")
	provider.moved = false
	check(1, "resolved")
	provider.red = true
	check(2, "open")
}

func TestWatchedBranchOperatorContactReceivesChangedFailureSet(t *testing.T) {
	f := setup(t)
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{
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
	provider := &branchFixture{head: strings.Repeat("a", 40), red: true, name: "first-build"}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time { return now }, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return provider }})
	count := func(pattern string) int {
		t.Helper()
		var n int
		if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=? AND origin_kind='controller' AND body LIKE ?`, f.home, f.operator, pattern).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if count("%develop is red%first-build%") != 1 || count("Branch develop is red%first-build%") != 1 {
		t.Fatal("opening should be delivered once to the operator-contact")
	}
	provider.name = "second-build"
	now = now.Add(time.Minute)
	for range 2 {
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if count("Branch develop is red%second-build%") != 1 {
		t.Fatal("changed failure should reach the operator-contact exactly once before reminders are due")
	}
}

func TestWatchedBranchContactFailureIsolatedByProject(t *testing.T) {
	f := setup(t)
	blockedProject, healthyProject := min(f.home, f.other), max(f.home, f.other)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	other := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Other contact"})
	for project, worker := range map[string]string{f.home: f.observer, f.other: other} {
		if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, project); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, project, worker); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.DB().Exec(`CREATE TRIGGER synthetic_contact_failure BEFORE INSERT ON inbox_messages
 WHEN NEW.project_id='` + blockedProject + `'
 BEGIN SELECT RAISE(ABORT, 'synthetic contact publish failure'); END`); err != nil {
		t.Fatal(err)
	}
	provider := &branchFixture{head: strings.Repeat("a", 40), red: true}
	m := instancehealth.New(f.store, instancehealth.Config{
		Now:      func() time.Time { return time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC) },
		BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return provider },
	})
	count := func(query, project string, want int) {
		t.Helper()
		var n int
		if err := f.store.DB().QueryRow(query, project).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: count=%d want=%d err=%v", project, n, want, err)
		}
	}
	assertProject := func(project string, want, wantIssue int) {
		t.Helper()
		count(`SELECT COUNT(*) FROM metadata WHERE key='instance_health:branch_ci:'||?||' develop'`, project, want)
		count(`SELECT COUNT(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open' AND subject=?||' develop'`, project, wantIssue)
		count(`SELECT COUNT(*) FROM inbox_messages WHERE project_id=? AND body LIKE 'Branch develop is red%'`, project, want)
	}
	if err := m.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "synthetic contact publish failure") {
		t.Fatalf("unexpected check result: %v", err)
	}
	assertProject(blockedProject, 0, 1)
	assertProject(healthyProject, 1, 1)
	if _, err := f.store.DB().Exec("DROP TRIGGER synthetic_contact_failure"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	assertProject(blockedProject, 1, 1)
	assertProject(healthyProject, 1, 1)
}

func TestWatchedBranchOpeningMetadataFailureIsolatedByProject(t *testing.T) {
	f := setup(t)
	blockedProject, healthyProject := min(f.home, f.other), max(f.home, f.other)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	other := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Other contact"})
	for project, worker := range map[string]string{f.home: f.observer, f.other: other} {
		if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, project); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, project, worker); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.DB().Exec(`CREATE TRIGGER synthetic_contact_failure BEFORE INSERT ON metadata
 WHEN NEW.key='instance_health:branch_operator_opening:` + blockedProject + ` develop'
 BEGIN SELECT RAISE(ABORT, 'synthetic branch opening metadata failure'); END`); err != nil {
		t.Fatal(err)
	}
	provider := &branchFixture{head: strings.Repeat("a", 40), red: true}
	m := instancehealth.New(f.store, instancehealth.Config{
		Now:      func() time.Time { return time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC) },
		BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return provider },
	})
	count := func(query, project string, want int) {
		t.Helper()
		var n int
		if err := f.store.DB().QueryRow(query, project).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: count=%d want=%d err=%v", project, n, want, err)
		}
	}
	assertProject := func(project string, want, wantIssue int) {
		t.Helper()
		count(`SELECT COUNT(*) FROM metadata WHERE key='instance_health:branch_ci:'||?||' develop'`, project, want)
		count(`SELECT COUNT(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open' AND subject=?||' develop'`, project, wantIssue)
		count(`SELECT COUNT(*) FROM inbox_messages WHERE project_id=? AND body LIKE 'Branch develop is red%'`, project, want)
	}
	if err := m.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "synthetic branch opening metadata failure") {
		t.Fatalf("unexpected check result: %v", err)
	}
	assertProject(blockedProject, 0, 1)
	warningID := func() string {
		t.Helper()
		var id string
		if err := f.store.DB().QueryRow(`SELECT id FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open' AND subject=?`, blockedProject+" develop").Scan(&id); err != nil || id == "" {
			t.Fatalf("open warning: id=%q err=%v", id, err)
		}
		return id
	}
	original := warningID()
	assertProject(healthyProject, 1, 1)
	if _, err := f.store.DB().Exec("DROP TRIGGER synthetic_contact_failure"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	assertProject(blockedProject, 1, 1)
	if id := warningID(); id != original {
		t.Fatalf("retry replaced warning: got %q want %q", id, original)
	}
	assertProject(healthyProject, 1, 1)
}

// The second watch serves a different own-push run, but lives in the same
// project as the test's selectively refused develop contact notice.
type secondBranchFixture struct{ branchFixture }

func (f *secondBranchFixture) BranchHead(_ context.Context, _, branch string) (string, error) {
	if branch == "main" {
		return strings.Repeat("b", 40), nil
	}
	return f.head, nil
}

func (f *secondBranchFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	inv, err := f.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
	if head[0] == 'b' {
		inv.Runs[0].HeadBranch = "main"
	}
	return inv, err
}

func TestWatchedBranchesIsolateSameProjectContactFailure(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop","main"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.observer); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`CREATE TRIGGER synthetic_branch_refusal BEFORE INSERT ON inbox_messages
 WHEN NEW.body LIKE 'Branch develop is red%' BEGIN SELECT RAISE(ABORT,'synthetic branch refusal'); END`); err != nil {
		t.Fatal(err)
	}
	provider := &secondBranchFixture{branchFixture{head: strings.Repeat("a", 40), red: true}}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return provider }})
	if err := m.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "synthetic branch refusal") {
		t.Fatalf("unexpected check: %v", err)
	}
	count := func(b string, want, wantIssue int) {
		t.Helper()
		var n int
		if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM metadata WHERE key='instance_health:branch_ci:'||?||' '||?`, f.home, b).Scan(&n); err != nil || n != want {
			t.Fatalf("branch %s state=%d want %d err=%v", b, n, want, err)
		}
		if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open' AND subject=?||' '||?`, f.home, b).Scan(&n); err != nil || n != wantIssue {
			t.Fatalf("branch %s issues=%d want %d err=%v", b, n, wantIssue, err)
		}
		if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM inbox_messages WHERE project_id=? AND body LIKE 'Branch '||?||' is red%'`, f.home, b).Scan(&n); err != nil || n != want {
			t.Fatalf("branch %s notices=%d want %d err=%v", b, n, want, err)
		}
	}
	count("develop", 0, 1)
	count("main", 1, 1)
	if _, err := f.store.DB().Exec("DROP TRIGGER synthetic_branch_refusal"); err != nil {
		t.Fatal(err)
	}
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	count("develop", 1, 1)
	count("main", 1, 1)
}

func TestWatchedBranchOpeningReachesContactBeforeRosterReload(t *testing.T) {
	f := setup(t)
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home, "operators": []string{f.operator, f.observer},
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
	// Model the next scheduled pass reading a changed operator roster.
	if _, err := f.store.DB().Exec(`CREATE TRIGGER synthetic_roster_refresh AFTER INSERT ON inbox_messages
 WHEN NEW.body LIKE 'Branch develop is red%' BEGIN DELETE FROM instance_operators WHERE worker_id=NEW.recipient_worker_id; END`); err != nil {
		t.Fatal(err)
	}
	provider := &branchFixture{head: strings.Repeat("a", 40), red: true}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return provider }})
	for range 2 {
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := pending(t, f.store, f.operator); len(got) != 1 || !strings.HasPrefix(got[0], "Branch develop is red") {
		t.Fatalf("contact notice: %v", got)
	}
	var n int
	if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM inbox_messages WHERE recipient_worker_id=? AND body LIKE '%branch_ci_failed%'`, f.observer).Scan(&n); err != nil || n != 1 {
		t.Fatalf("other operator notices=%d err=%v", n, err)
	}
}

func TestWatchedBranchReportsChecklessStartupFailureAndRetainsThroughCancellation(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &branchFixture{head: strings.Repeat("a", 40), checkless: true, workflowConclusion: "startup_failure"}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time { return now }, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func(want string) {
		t.Helper()
		now = now.Add(time.Minute)
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.State == want {
				return
			}
		}
		t.Fatalf("no branch issue in state %s", want)
	}
	check("open")
	p.head, p.checkless, p.workflowConclusion = strings.Repeat("c", 40), false, "cancelled"
	check("open")
	p.head, p.workflowConclusion = strings.Repeat("d", 40), "success"
	check("resolved")
}

type movingGreenAttemptFixture struct {
	moveHeadOnRead int
	branchFixture
	inventoryReads, moveOnRead int
	rerunCompleted             bool
	rerun                      reviewprovider.ActionsHeadRun
	rerunJobReads              int
}

func (f *movingGreenAttemptFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	inv, err := f.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
	f.inventoryReads++
	run := &inv.Runs[0]
	run.ID, run.Repository, run.RepositoryID, run.HeadSHA = 10, repo, id, head
	if f.moveOnRead > 0 && f.inventoryReads >= f.moveOnRead {
		run.RunAttempt = 2
		if !f.rerunCompleted {
			run.Status, run.Conclusion = "queued", ""
		}
		f.rerun = *run
	}
	if f.inventoryReads == f.moveHeadOnRead {
		f.head = strings.Repeat("b", 40)
	}
	return inv, err
}

func (f *movingGreenAttemptFixture) ObserveActionsRunAttempt(_ context.Context, repo string, repositoryID, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
	if !f.rerunCompleted || repo != f.rerun.Repository || repositoryID != f.rerun.RepositoryID || runID != f.rerun.ID || attempt != 2 {
		return reviewprovider.ActionsRunObservation{}, fmt.Errorf("unexpected exact attempt: %s/%d/%d/%d", repo, repositoryID, runID, attempt)
	}
	f.rerunJobReads++
	return reviewprovider.ActionsRunObservation{
		Run:  f.rerun,
		Jobs: []reviewprovider.ActionsJob{{CheckRunID: 5, Name: "real check", HeadSHA: f.rerun.HeadSHA, Status: "completed", Conclusion: "success"}},
	}, nil
}

func TestWatchedBranchConfirmsGreenAttemptEvenWithoutHeadMovement(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &movingGreenAttemptFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true}, moveOnRead: 5}
	m := instancehealth.New(f.store, instancehealth.Config{
		BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p },
	})
	check := func(reads int, state string) {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if p.inventoryReads != reads {
			t.Fatalf("inventory reads=%d want=%d", p.inventoryReads, reads)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.State == state {
				return
			}
		}
		t.Fatalf("no branch issue in state %s", state)
	}
	check(3, "open") // Red brackets the final checks read with attempt evidence.
	p.red = false
	p.workflowConclusion = "success"
	check(5, "open")                     // Attempt 2 queues on the same SHA during confirmation.
	p.rerunCompleted, p.red = true, true // Indexed attempt 1 check is still stale.
	check(11, "resolved")                // Includes one last bounded attempt read after results.
	if p.rerunJobReads != 1 {
		t.Fatalf("exact completed rerun job reads=%d, want 1", p.rerunJobReads)
	}
}

type unattributedPushBranchFixture struct {
	branchFixture
	companionBranch string
}

func (f *unattributedPushBranchFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	inv, err := f.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
	inv.Runs[2].HeadBranch = f.companionBranch
	inv.Runs[2].WorkflowID = 300
	inv.Runs[2].Status, inv.Runs[2].Conclusion = "completed", "failure"
	return inv, err
}

func TestWatchedBranchWarningWaitsForConfirmationOfSameAttempt(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &movingGreenAttemptFixture{
		branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true},
		moveOnRead:    5, rerunCompleted: true,
	}
	m := instancehealth.New(f.store, instancehealth.Config{
		BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p },
	})
	check := func(want string) {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.Subject == f.home+" develop" && issue.State == want {
				return
			}
		}
		t.Fatalf("no branch warning in state %s", want)
	}
	check("open")
	p.red, p.workflowConclusion = false, "success"
	check("open") // Same run ID and completed status, but confirmation moved to attempt 2.
	if p.inventoryReads != 5 || p.rerunJobReads != 0 {
		t.Fatalf("unexpected reads during confirmation: inventories=%d exact=%d", p.inventoryReads, p.rerunJobReads)
	}
	check("resolved") // Both confirmation inventories now agree with the exact attempt.
	if p.rerunJobReads != 1 {
		t.Fatalf("stable completed attempt was not read exactly once: %d", p.rerunJobReads)
	}
}

func TestWatchedBranchWarningWaitsForPushAttribution(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &unattributedPushBranchFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true}, companionBranch: "other"}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func(want string) {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.State == want {
				return
			}
		}
		t.Fatalf("no branch warning in state %s", want)
	}
	check("open")
	p.red, p.workflowConclusion, p.companionBranch = false, "success", ""
	check("open")
	p.companionBranch = "other"
	check("resolved")
}

func TestWatchedBranchBindsRepositoryIndependentlyOfActionsRuns(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &branchFixture{head: strings.Repeat("a", 40), red: true}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func(wantState string) {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.State == wantState {
				return
			}
		}
		t.Fatalf("no branch issue in state %s", wantState)
	}
	check("open")
	reads := p.readHeads
	p.repositoryID = 102
	check("open")
	if p.readHeads != reads {
		t.Fatal("ran branch reads before establishing repository identity")
	}
	p.repositoryID, p.red, p.statusOnly = 101, false, true
	check("resolved")
}

func TestWatchedBranchNoticesOnlyExactHeadFailuresAndReportsOverflowOnce(t *testing.T) {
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
	p := &branchFixture{head: strings.Repeat("a", 40), name: "old failure", red: true}
	check := func() {
		t.Helper()
		// A fresh monitor also checks that deduplication survives restart.
		m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	assertNotices := func(n int, exactText string) {
		t.Helper()
		var total, exact int
		if err := f.store.DB().QueryRow(`SELECT COUNT(*),COALESCE(SUM(body=?),0) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=? AND origin_kind='controller' AND body LIKE 'Branch develop is red%'`, exactText, f.home, f.observer).Scan(&total, &exact); err != nil || total != n || exact != 1 {
			t.Fatalf("contact count=%d exact=%d want=%d/%d err=%v", total, exact, n, 1, err)
		}
	}
	check()
	p.passingCompanion = true
	check()
	assertNotices(1, "Branch develop is red at aaaaaaaaaaaa. Failed checks: old failure.")
	var warningState string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT state FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=?`, f.home+" develop").Scan(&warningState); err != nil || warningState != "open" {
		t.Fatalf("passing companion cleared same-head warning: state=%q err=%v", warningState, err)
	}
	p.passingCompanion = false
	p.head, p.name, p.pendingStatus = strings.Repeat("b", 40), "current failure", true
	check()
	assertNotices(2, "Branch develop is red at bbbbbbbbbbbb. Failed checks: current failure.")

	retained := make([]string, 4000)
	ids := make([]string, len(retained))
	for i := range retained {
		retained[i] = fmt.Sprintf("retained %04d", i)
		ids[i] = fmt.Sprintf("workflow:100:%s", retained[i])
	}
	raw, err := json.Marshal(map[string]any{"repository_id": 101, "failed": retained, "failed_ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	key := "instance_health:branch_ci:" + f.home + " develop"
	if _, err := f.store.DB().Exec(`UPDATE metadata SET value=? WHERE key=?`, string(raw), key); err != nil {
		t.Fatal(err)
	}
	p.head, p.name = strings.Repeat("c", 40), "overflow failure"
	check()
	check()
	assertNotices(3, "Branch develop is red at cccccccccccc. Failed checks: overflow failure. The retained failure history is full; the prior failure set remains recorded.")
	var count, overflow int
	if err := f.store.DB().QueryRow(`SELECT json_array_length(value,'$.failed'),json_extract(value,'$.overflow') FROM metadata WHERE key=?`, key).Scan(&count, &overflow); err != nil || count != 4000 || overflow != 1 {
		t.Fatalf("retained count=%d overflow=%d err=%v", count, overflow, err)
	}
}

func TestWatchedBranchConfirmsAttemptsAfterEarlierHeadChecks(t *testing.T) {
	for name, offset := range map[string]int{"initial confirmation head": 2, "pre-final confirmation head": 3} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
				t.Fatal(err)
			}
			p := &branchFixture{head: strings.Repeat("a", 40), red: true}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			check := func(want string) {
				t.Helper()
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				for _, issue := range issues(t, f.store) {
					if issue.Kind == "branch_ci_failed" && issue.State == want {
						return
					}
				}
				t.Fatalf("expected branch issue %s", want)
			}
			check("open")
			p.red = false
			p.workflowConclusion = "success"
			p.queueOnHeadRead = p.readHeads + offset
			check("open")
			p.pending = false
			check("resolved")
		})
	}
}

type movingStatusFixture struct {
	branchFixture
	reads     int
	fromEmpty bool
}

func (f *movingStatusFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	inv, err := f.branchFixture.CIResults(ctx, repo, head)
	f.reads++
	if f.fromEmpty {
		if f.reads == 4 {
			inv.Statuses = []reviewprovider.CICommitStatus{{ID: 2, Context: "external check", State: "pending"}}
		}
		return inv, err
	}
	switch f.reads {
	case 1, 2, 3, 4:
		inv.Statuses[0].State = "failure"
	case 6:
		inv.Statuses[0].State = "pending"
		inv.Statuses[0].ID = 2
	}
	return inv, err
}

func TestWatchedBranchConfirmsExternalStatusesBeforeRecovery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fromEmpty bool
	}{{"existing status changes", false}, {"first status appears", true}} {
		t.Run(tc.name, func(t *testing.T) {
			fromEmpty := tc.fromEmpty
			f := setup(t)
			if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
				t.Fatal(err)
			}
			p := &movingStatusFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), statusOnly: !fromEmpty, red: fromEmpty}, fromEmpty: fromEmpty}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			check := func(reads int, want string) {
				t.Helper()
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				if p.reads != reads {
					t.Fatalf("status inventories=%d want=%d", p.reads, reads)
				}
				for _, issue := range issues(t, f.store) {
					if issue.Kind == "branch_ci_failed" && issue.State == want {
						return
					}
				}
				t.Fatalf("expected branch issue %s", want)
			}
			redReads := 2 // Actions-only red needs no additional status-only proof.
			if !fromEmpty {
				redReads = 4 // Recheck the external fact after the final Actions read.
			}
			check(redReads, "open")
			p.red = false
			check(redReads+2, "open")     // First confirmation sees the change and stops.
			check(redReads+7, "resolved") // Stable recovery includes the final post-Actions read.
		})
	}
}

type rotatingBranchBindingFixture struct {
	branchFixture
	selected         string
	rotateOnHeadRead int
	rotate           func() error
}

func (f *rotatingBranchBindingFixture) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	head, err := f.branchFixture.BranchHead(ctx, repo, branch)
	if err == nil && f.readHeads == f.rotateOnHeadRead {
		err = f.rotate()
	}
	return head, err
}

func (f *rotatingBranchBindingFixture) BranchBindingCurrent(ctx context.Context, tx *sql.Tx, project string) (bool, error) {
	var current string
	err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, "test_branch_binding:"+project).Scan(&current)
	return current == f.selected, err
}

func TestWatchedBranchKeepsVerdictFromSupersededCapabilityOutOfStorage(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.observer); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	key := "test_branch_binding:" + f.home
	if _, err := f.store.DB().Exec(`INSERT INTO metadata(key,value) VALUES(?, 'capability-a')`, key); err != nil {
		t.Fatal(err)
	}
	p := &rotatingBranchBindingFixture{
		branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true},
		selected:      "capability-a",
		rotate: func() error {
			_, err := f.store.DB().Exec(`UPDATE metadata SET value='capability-b' WHERE key=?`, key)
			return err
		},
	}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func(want string) {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.State == want {
				return
			}
		}
		t.Fatalf("expected branch issue %s", want)
	}
	check("open")
	p.red = false
	p.workflowConclusion = "success"
	p.rotateOnHeadRead = p.readHeads + 2
	check("open")
	p.selected = "capability-b"
	check("resolved")

	wantNotices := 1
	assertNotices := func(want int) {
		t.Helper()
		var got int
		if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM inbox_messages
 WHERE project_id=? AND recipient_worker_id=? AND body LIKE 'Branch develop is red%'`,
			f.home, f.observer).Scan(&got); err != nil || got != want {
			t.Fatalf("contact notice count=%d, want %d (%v)", got, want, err)
		}
	}
	assertNotices(wantNotices)

	// A newly red head would send a notice if accepted. The old capability
	// must not publish it; the same observation on the live binding can.
	p.head, p.red, p.workflowConclusion = strings.Repeat("b", 40), true, "failure"
	p.selected = "capability-a"
	check("resolved")
	for _, issue := range issues(t, f.store) {
		if issue.Kind == "branch_ci_failed" && issue.State == "open" {
			t.Fatalf("stale binding opened a branch issue for %q", issue.Subject)
		}
	}
	assertNotices(wantNotices)
	p.selected = "capability-b"
	check("open")
	assertNotices(wantNotices + 1)
}

func TestWatchedBranchBindingReadErrorIsolatedByProject(t *testing.T) {
	f := setup(t)
	providers := make(map[string]instancehealth.BranchCIReader)
	for _, project := range []string{f.home, f.other} {
		if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, project); err != nil {
			t.Fatal(err)
		}
		providers[project] = &rotatingBranchBindingFixture{
			branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true},
			selected:      "capability-a",
		}
	}
	setBinding := func(project string) {
		t.Helper()
		if _, err := f.store.DB().Exec(`INSERT INTO metadata(key,value) VALUES(?, 'capability-a')`, "test_branch_binding:"+project); err != nil {
			t.Fatal(err)
		}
	}
	setBinding(f.other)
	m := instancehealth.New(f.store, instancehealth.Config{
		BranchCI: func(_ context.Context, project string) instancehealth.BranchCIReader { return providers[project] },
	})
	assertPersisted := func(project string, want int) {
		t.Helper()
		for _, query := range []string{
			`SELECT COUNT(*) FROM metadata WHERE key='instance_health:branch_ci:'||?||' develop'`,
			`SELECT COUNT(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open' AND subject=?||' develop'`,
		} {
			var got int
			if err := f.store.DB().QueryRow(query, project).Scan(&got); err != nil || got != want {
				t.Fatalf("project %s: got %d, want %d (%v)", project, got, want, err)
			}
		}
	}
	if err := m.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "branch CI binding "+f.home) {
		t.Fatalf("project binding read error not reported: %v", err)
	}
	assertPersisted(f.home, 0)
	assertPersisted(f.other, 1)

	setBinding(f.home)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertPersisted(f.home, 1)
	assertPersisted(f.other, 1)
}

func TestWatchedBranchConfirmsHeadAfterPassingEvidence(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &movingGreenAttemptFixture{
		branchFixture:  branchFixture{head: strings.Repeat("a", 40), red: true},
		moveHeadOnRead: 4,
	}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func(want string) {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.State == want {
				return
			}
		}
		t.Fatalf("expected branch issue %s", want)
	}
	check("open")
	p.red = false
	p.workflowConclusion = "success"
	check("open")
	check("resolved")
}

type statusChangesDuringActionsFixture struct {
	branchFixture
	actionsReads int
	changeOnRead int
	lateStatus   string
	status       string
}

func (f *statusChangesDuringActionsFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	f.actionsReads++
	if f.actionsReads == f.changeOnRead {
		f.status = f.lateStatus
	}
	return f.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
}

func (f *statusChangesDuringActionsFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	result, err := f.branchFixture.CIResults(ctx, repo, head)
	result.Statuses[0].State = f.status
	return result, err
}

func TestWatchedBranchRechecksStatusAfterFinalActionsRead(t *testing.T) {
	for _, lateState := range []string{"pending", "failure"} {
		for _, read := range []int{4, 5} {
			t.Run(fmt.Sprintf("%s/read-%d", lateState, read), func(t *testing.T) {
				f := setup(t)
				if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
					t.Fatal(err)
				}
				p := &statusChangesDuringActionsFixture{branchFixture: branchFixture{
					head: strings.Repeat("a", 40), statusOnly: true,
				}, status: "failure"}
				m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
				check := func(want string) {
					t.Helper()
					if err := m.Check(t.Context()); err != nil {
						t.Fatal(err)
					}
					for _, issue := range issues(t, f.store) {
						if issue.Kind == "branch_ci_failed" && issue.State == want {
							return
						}
					}
					t.Fatalf("expected branch issue %s", want)
				}
				check("open")
				p.status, p.changeOnRead, p.lateStatus = "success", p.actionsReads+read, lateState
				check("open")
				if p.status != lateState || p.actionsReads != p.changeOnRead {
					t.Fatalf("fixture did not change status during Actions read %d", read)
				}
				p.status = "success"
				check("resolved")

			})
		}
	}
}

type partialCheckInventoryFixture struct {
	branchFixture
	statusOnlyConfirmation  int
	statusFallbacks         int
	actionsReads            int
	pendingOnFinalActions   bool
	omitCheckAfterFirstRead bool
	checkReads              int
}

func (f *partialCheckInventoryFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	f.checkReads++
	if f.checkReads == f.statusOnlyConfirmation {
		return reviewprovider.CIResultInventory{}, &reviewprovider.Error{Code: "provider_unavailable"}
	}
	inv, err := f.branchFixture.CIResults(ctx, repo, head)
	if f.omitCheckAfterFirstRead && f.checkReads > 1 {
		inv.Checks = slices.DeleteFunc(inv.Checks, func(check reviewprovider.CICheckRun) bool { return check.ID == 1 })
	}
	inv.Statuses = []reviewprovider.CICommitStatus{{ID: 4, Context: "external", State: "failure"}}
	return inv, err
}

func (f *partialCheckInventoryFixture) CIStatuses(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	f.statusFallbacks++
	return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head, Statuses: []reviewprovider.CICommitStatus{
		{ID: 4, Context: "external", State: "failure"},
	}}, nil
}

func (f *partialCheckInventoryFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	f.actionsReads++
	if f.pendingOnFinalActions && f.actionsReads == 4 {
		return reviewprovider.ActionsHeadInventory{Repository: repo, RepositoryID: id, HeadSHA: head, Runs: []reviewprovider.ActionsHeadRun{
			{CheckSuiteID: 40, WorkflowID: 400, RunAttempt: 1, Status: "queued", Event: "push", HeadBranch: "develop"},
		}}, nil
	}
	return f.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
}

func TestWatchedBranchRetainsPriorRedCheckUntilFinalInventoryComplete(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &partialCheckInventoryFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true}}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func(want string) {
		t.Helper()
		p.checkReads, p.actionsReads = 0, 0
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		var raw string
		if err := f.store.DB().QueryRow(`SELECT json_extract(value,'$.failed') FROM metadata WHERE key='instance_health:branch_ci:'||?||' develop'`, f.home).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if raw != want {
			t.Fatalf("retained failures = %s, want %s", raw, want)
		}
	}
	check(`["external","real check"]`)
	p.head, p.red, p.statusOnly, p.statusOnlyConfirmation = strings.Repeat("b", 40), false, true, 2
	check(`["external","real check"]`)
	if p.statusFallbacks != 1 {
		t.Fatalf("status fallback reads = %d, want 1", p.statusFallbacks)
	}
	p.statusOnlyConfirmation = 3
	check(`["external","real check"]`)
	if p.statusFallbacks != 2 {
		t.Fatalf("late status fallback reads = %d, want 2 cumulative", p.statusFallbacks)
	}
	p.statusOnlyConfirmation, p.pendingOnFinalActions = 0, true
	check(`["external","real check"]`)
	if p.actionsReads != 4 {
		t.Fatalf("Actions after late read = %d, want 4", p.actionsReads)
	}
	p.pendingOnFinalActions = false
	p.statusOnly, p.passingCompanion, p.omitCheckAfterFirstRead = false, true, true
	check(`["external","real check"]`)
	p.omitCheckAfterFirstRead = false
	check(`["external"]`)
}

type headMovesDuringConfirmationFixture struct {
	branchFixture
	actionsReads int
	moveOnRead   int
}

func (f *headMovesDuringConfirmationFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	f.actionsReads++
	if f.actionsReads == f.moveOnRead {
		f.head = strings.Repeat("b", 40)
	}
	return f.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
}

func TestWatchedBranchKeepsIssueWhenHeadMovesDuringFinalProviderConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		clearing bool
		read     int
	}{
		{"opening earlier", false, 2}, {"opening final", false, 3},
		{"clearing earlier", true, 3}, {"clearing final", true, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
				t.Fatal(err)
			}
			p := &headMovesDuringConfirmationFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true}}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			checkOpen := func(want int) {
				t.Helper()
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				var got int
				if err := f.store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open'`).Scan(&got); err != nil || got != want {
					t.Fatalf("open branch issues=%d, want %d: %v", got, want, err)
				}
			}
			if tc.clearing {
				checkOpen(1)
				p.red = false
				p.workflowConclusion = "success"
				p.moveOnRead = p.actionsReads + tc.read
				checkOpen(1)
			} else {
				p.moveOnRead = tc.read
				checkOpen(0)
			}
			if p.head != strings.Repeat("b", 40) || p.actionsReads < p.moveOnRead {
				t.Fatal("fixture did not move the branch during confirmation")
			}
		})
	}
}

func TestWatchedBranchDropsRecoveredStatusAfterFinalActionsRead(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &statusChangesDuringActionsFixture{branchFixture: branchFixture{
		head: strings.Repeat("a", 40), statusOnly: true,
	}, status: "failure", changeOnRead: 3, lateStatus: "success"}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p.actionsReads != 4 || p.status != "success" {
		t.Fatal("fixture did not recover during final Actions confirmation")
	}
	for _, issue := range issues(t, f.store) {
		if issue.Kind == "branch_ci_failed" {
			t.Fatalf("recovered external status opened a warning: %+v", issue)
		}
	}
}

type jobRecoversDuringActionsFixture struct {
	branchFixture
	actionsReads int
}

func (f *jobRecoversDuringActionsFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	f.actionsReads++
	if f.actionsReads == 3 {
		f.red = false
	}
	return f.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
}

func (f *jobRecoversDuringActionsFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	inventory, err := f.branchFixture.CIResults(ctx, repo, head)
	inventory.Statuses = []reviewprovider.CICommitStatus{{ID: 9, Context: "external failure", State: "failure"}}
	return inventory, err
}

func TestWatchedBranchLateStatusInventoryCannotReportRecoveredJob(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	p := &jobRecoversDuringActionsFixture{branchFixture: branchFixture{
		head: strings.Repeat("a", 40), red: true, name: "unit", workflowConclusion: "failure",
	}}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p.actionsReads != 4 || p.red {
		t.Fatal("fixture did not recover during last Actions read")
	}
	var detail string
	if err := f.store.DB().QueryRow(`SELECT detail FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open'`).Scan(&detail); err != nil {
		t.Fatal("independently confirmed external failure was not retained", err)
	}
	if !strings.Contains(detail, "external failure") || strings.Contains(detail, "unit") {
		t.Fatalf("late check inventory did not retain only the independent external failure: %q", detail)
	}
}
