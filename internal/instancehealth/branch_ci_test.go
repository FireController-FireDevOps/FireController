package instancehealth_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

type fakeBranches struct {
	heads        map[string]string
	results      map[string]reviewprovider.CIResultInventory
	runs         map[string]reviewprovider.ActionsHeadInventory
	parents      map[string]string
	lastBranch   string
	actionsCalls map[string]int
	scheduled    map[string]reviewprovider.ScheduledRunPage // by branch; empty and complete when unset
	settled      map[string]bool                            // by workflow file
}

func (f *fakeBranches) ScheduledRuns(_ context.Context, _ string, _ int64, branch string) (reviewprovider.ScheduledRunPage, error) {
	if page, ok := f.scheduled[branch]; ok {
		return page, nil
	}
	return reviewprovider.ScheduledRunPage{Complete: true}, nil
}

func (f *fakeBranches) ScheduleSettled(_ context.Context, _ string, _ int64, _, file string, _ time.Time) (bool, error) {
	settled, ok := f.settled[file]
	if !ok {
		return false, nil
	}
	return settled, nil
}

func (f *fakeBranches) ActionsRunAttempt(context.Context, reviewprovider.ActionsHeadRun) (reviewprovider.ActionsAttempt, error) {
	return reviewprovider.ActionsAttempt{}, errors.New("unavailable fixture")
}

func (f *fakeBranches) FirstParent(_ context.Context, _, sha string) (string, error) {
	if parent, ok := f.parents[sha]; ok {
		return parent, nil
	}
	return "", errors.New("unreadable")
}

func (f *fakeBranches) ActionsRunsForHead(_ context.Context, repo string, repoID int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	if f.actionsCalls == nil {
		f.actionsCalls = map[string]int{}
	}
	f.actionsCalls[head]++
	row, found := f.runs[head]
	if !found {
		return row, errors.New("unavailable fixture")
	}
	row.Repository, row.RepositoryID, row.HeadSHA = repo, repoID, head
	row.Runs = append([]reviewprovider.ActionsHeadRun(nil), row.Runs...)
	for i := range row.Runs {
		run := &row.Runs[i]
		run.Repository, run.RepositoryID, run.HeadSHA, run.HeadBranch = repo, repoID, head, f.lastBranch
		run.ID, run.WorkflowID, run.RunNumber, run.RunAttempt = run.CheckSuiteID, run.CheckSuiteID, 1, 1
		run.Status, run.Conclusion = "completed", "success"
	}
	return row, nil
}

func (f *fakeBranches) BranchHead(_ context.Context, _, branch string) (string, error) {
	f.lastBranch = branch
	if head, ok := f.heads[branch]; ok {
		return head, nil
	}
	return "", errors.New("unreadable")
}

func (f *fakeBranches) CIResults(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	row := f.results[head]
	row.Repository, row.HeadSHA = repo, head
	row.Checks = append([]reviewprovider.CICheckRun(nil), row.Checks...)
	for i := range row.Checks {
		row.Checks[i].HeadSHA = head
	}
	return row, nil
}

func checkRun(id int64, name, status, conclusion string, at time.Time) reviewprovider.CICheckRun {
	return reviewprovider.CICheckRun{ID: id, SuiteID: 1, Name: name, Status: status, Conclusion: conclusion, StartedAt: at, CompletedAt: at}
}

// A watched branch whose head CI is red opens one branch_ci_failed issue for
// the operators, naming the broken range once it was seen green. Running,
// unreadable or cancelled-only heads leave the issue as it is; a green head
// or unwatching the branch clears it. The list is set at project creation
// and replaced under a revision guard.
func TestWatchedBranchCIAlertsOperators(t *testing.T) {
	f := setup(t)
	f.route()
	game := f.create("/api/v1/projects", map[string]any{"name": "Game", "repository": "example/game", "watched_branches": []string{"main", "develop"}})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", game); err != nil {
		t.Fatal(err)
	}
	setCoordinator := func(project, worker, mode string) {
		t.Helper()
		for path, request := range map[string]map[string]any{
			"/roles/coordinator":                         {"worker_id": worker, "expected_revision": 0},
			"/settings/" + settingsmodel.CoordinatorFeed: {"scope": "project", "value": mode, "expected_revision": 0},
		} {
			w := f.do(http.MethodPut, "/api/v1/projects/"+project+path, f.admin, "", request)
			if w.Code != http.StatusOK {
				t.Fatalf("setting coordinator %s: %d %s", path, w.Code, w.Body.String())
			}
		}
	}
	coordinator := f.create("/api/v1/projects/"+game+"/workers", map[string]string{"name": "Coordinator"})
	setCoordinator(game, coordinator, "quiet")
	assertCoordinator := func(active, history int, checks string) {
		t.Helper()
		var pending, total, quiet int
		var latest string
		err := f.store.DB().QueryRow(`SELECT count(*),coalesce(sum(c.inactive=0),0),coalesce(sum(c.quiet=1),0),
 coalesce(max(CASE WHEN c.inactive=0 THEN c.checks END),'') FROM inbox_branch_notices c
 JOIN inbox_messages m ON m.project_id=c.project_id AND m.id=c.message_id WHERE m.project_id=? AND m.recipient_worker_id=?`, game, coordinator).
			Scan(&total, &pending, &quiet, &latest)
		if err != nil || pending != active || total != history || latest != checks || quiet != 0 { // the quiet feed still wakes for a red branch
			t.Fatalf("coordinator projection pending=%d total=%d quiet=%d checks=%q error=%v", pending, total, quiet, latest, err)
		}
	}
	if w := f.do(http.MethodGet, "/api/v1/projects/"+game+"/watched-branches", f.admin, "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"branches":["main","develop"],"revision":1`) {
		t.Fatal("created list", w.Code, w.Body.String())
	}
	watched := "/api/v1/projects/" + f.other + "/settings/" + settingsmodel.WatchedBranches
	if w := f.do(http.MethodPut, watched, f.admin, "", map[string]any{"scope": "project", "expected_revision": 1, "value": "main"}); w.Code != http.StatusConflict {
		t.Fatal("stale revision accepted", w.Code, w.Body.String())
	}
	if w := f.do(http.MethodPut, watched, f.admin, "", map[string]any{"scope": "project", "expected_revision": 0, "value": "refs/heads/main"}); w.Code != http.StatusBadRequest {
		t.Fatal("ref accepted", w.Code, w.Body.String())
	}

	green, red, redder := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	t0 := time.Now().UTC().Add(-time.Hour)
	reader := &fakeBranches{heads: map[string]string{"main": green, "develop": green}, results: map[string]reviewprovider.CIResultInventory{
		green: {Checks: []reviewprovider.CICheckRun{checkRun(1, "Validation", "completed", "success", t0), checkRun(2, "Docs", "completed", "skipped", t0)}},
		// A failed run rerun green is green; a cancelled one is not a failure.
		red: {Checks: []reviewprovider.CICheckRun{checkRun(3, "Validation", "completed", "failure", t0), checkRun(4, "Validation", "completed", "success", t0.Add(time.Minute)), checkRun(5, "Lint", "completed", "cancelled", t0)},
			Statuses: []reviewprovider.CICommitStatus{{ID: 6, Context: "Smoke Gate", State: "failure", UpdatedAt: t0}}},
		redder: {Checks: []reviewprovider.CICheckRun{checkRun(7, "Validation", "in_progress", "", t0), checkRun(8, "Compile", "completed", "failure", t0)}},
	}, runs: map[string]reviewprovider.ActionsHeadInventory{}}
	// Suite 1 is the branch's own push CI.
	for _, head := range []string{green, red, redder} {
		reader.runs[head] = reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, Event: "push"}}}
	}
	now := time.Now().UTC()
	newMonitor := func() *instancehealth.Monitor {
		return instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			return backuphealth.LocalRecord{}, nil
		}, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader }})
	}
	m := newMonitor()
	branchIssues := func() map[string]instancehealth.Issue {
		out := map[string]instancehealth.Issue{}
		for name, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" {
				out[name] = issue
			}
		}
		return out
	}
	countNotices := func() (sent int) {
		_ = f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE body LIKE 'FireController health %branch_ci_failed%'`).Scan(&sent)
		return sent
	}
	detail := func(subject string) string {
		var out string
		_ = f.store.DB().QueryRow(`SELECT detail FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'`, subject).Scan(&out)
		return out
	}
	_ = m.Check(t.Context())
	if got := branchIssues(); len(got) != 0 {
		t.Fatal("green branches alerted", got)
	}
	if reader.actionsCalls[green] != 2 { // two watched branches on the same exact head
		t.Fatalf("want one bounded read per candidate-green branch, got %d", reader.actionsCalls[green])
	}
	assertCoordinator(0, 0, "")
	before := len(pending(t, f.store, f.operator))
	reader.heads["develop"] = red
	_ = m.Check(t.Context())
	subject := "branch_ci_failed:" + game + " develop"
	if got := branchIssues(); len(got) != 1 || got[subject+"/open"].Severity != "warning" {
		t.Fatal("want one open develop issue", got)
	}
	// The project's coordinator owns it: no operator notice, banner or push. The
	// coordinator feed already told the coordinator, so the condition adds only
	// reminders (19 Dec 2026: a project's red branch is not an instance fault).
	owner := func(subject string) (project, recipient string) {
		_ = f.store.DB().QueryRow(`SELECT project_id,recipient FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'`, subject).Scan(&project, &recipient)
		return project, recipient
	}
	if project, recipient := owner(game + " develop"); project != game || recipient != coordinator {
		t.Fatal("not owned by the project coordinator", project, recipient)
	}
	if notices := pending(t, f.store, f.operator); len(notices) != before {
		t.Fatal("operators told about a project's branch", notices[before:])
	}
	if d := detail(game + " develop"); !strings.Contains(d, "Smoke Gate failed") || strings.Contains(d, "Validation") || !strings.Contains(d, "example/game/compare/"+green[:12]+"..."+red[:12]) {
		t.Fatal("detail", d)
	}
	for _, body := range pending(t, f.store, coordinator) {
		if strings.Contains(body, "this project's coordinator") {
			t.Fatal("coordinator told twice", body)
		}
	}
	assertCoordinator(1, 1, "Smoke Gate")
	// A restarted controller (every deploy) still knows the last green head,
	// and a new head failing the same checks keeps the one issue silently.
	m = newMonitor()
	opened := countNotices()
	sameCause := strings.Repeat("f", 40)
	reader.results[sameCause] = reader.results[red]
	reader.runs[sameCause] = reader.runs[red]
	reader.heads["develop"] = sameCause
	_ = m.Check(t.Context())
	if got := branchIssues(); len(got) != 1 || !strings.Contains(detail(game+" develop"), "compare/"+green[:12]+"..."+sameCause[:12]) || countNotices() != opened {
		t.Fatal("restart lost the last green, or the same failures notified again", got)
	}
	assertCoordinator(1, 1, "Smoke Gate")
	// A different set of failed checks is a new break and is notified again
	// through the coordinator feed (7e26126 then a474836 sat silent for an hour,
	// 12 Dec 2026). Still red, running or unreadable keeps the one issue; an
	// owned condition never turns critical.
	reader.heads["develop"] = redder
	now = now.Add(2 * time.Hour)
	_ = m.Check(t.Context())
	if got := branchIssues(); len(got) != 1 || got[subject+"/open"].Severity != "warning" || len(pending(t, f.store, f.operator)) != before || !strings.Contains(detail(game+" develop"), "Compile failed") {
		t.Fatal("changed failures", got)
	}
	assertCoordinator(1, 2, "Compile")
	at := countNotices()
	_ = m.Check(t.Context())
	if countNotices() != at {
		t.Fatal("unchanged failures notified again")
	}
	delete(reader.heads, "develop")
	_ = m.Check(t.Context())
	reader.heads["develop"] = strings.Repeat("d", 40)
	_ = m.Check(t.Context())
	if got := branchIssues(); len(got) != 1 || got[subject+"/open"].State != "open" {
		t.Fatal("unknown head cleared the issue", got)
	}
	// A running head on a red branch is judged by the newest finished commit
	// behind it: pushes land faster than CI finishes, so waiting for a green
	// head left FireController develop's alert open for ten hours (19 Dec
	// 2026). A finished red commit behind it keeps the issue.
	runningHead, runningParent, recovered := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	for _, head := range []string{runningHead, runningParent} {
		reader.results[head] = reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{checkRun(15, "Validation", "in_progress", "", t0)}}
		reader.runs[head] = reader.runs[green]
	}
	reader.results[recovered], reader.runs[recovered] = reader.results[green], reader.runs[green]
	reader.parents = map[string]string{runningHead: redder}
	reader.heads["develop"] = runningHead
	_ = m.Check(t.Context())
	if got := branchIssues(); got[subject+"/open"].State != "open" {
		t.Fatal("a red commit behind a running head cleared the issue", got)
	}
	// Do not step through a failed Actions read at the known red head
	// and claim recovery from a much older green.
	reader.parents[redder] = recovered
	saved := reader.runs[redder]
	delete(reader.runs, redder)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := branchIssues(); got[subject+"/open"].State != "open" {
		t.Fatal("unreadable parent cleared the failure", got)
	}
	reader.runs[redder] = saved
	reader.parents = map[string]string{runningHead: runningParent, runningParent: recovered, recovered: redder}
	_ = m.Check(t.Context())
	if got := branchIssues(); len(got) != 1 || got[subject+"/resolved"].State != "resolved" {
		t.Fatal("a green commit behind a running head left it open", got)
	}
	reader.parents = nil
	reader.heads["develop"] = green
	_ = m.Check(t.Context())
	if got := branchIssues(); len(got) != 1 || got[subject+"/resolved"].State != "resolved" {
		t.Fatal("green head left it open", got)
	}
	assertCoordinator(0, 2, "")
	// Only the branch's own push CI counts. A PR's workflow_run callback is
	// filed under the default branch head; GitHub's dynamic Automatic
	// Dependency Submission fails on registry 429s; another app or a run kind
	// GitHub adds later is not the branch's CI either. Failed or still
	// running, none of them makes the head red.
	callback := strings.Repeat("e", 40)
	push, publish := checkRun(9, "Validation", "completed", "success", t0), checkRun(10, "Resolve Exact Runtime Publication Source", "completed", "failure", t0)
	running := checkRun(11, "Build Runtime Images", "in_progress", "", t0)
	// GitHub's Automatic Dependency Submission hit Maven Central's 429.
	submission := checkRun(12, "submit-gradle", "completed", "failure", t0)
	future := checkRun(13, "Something new", "completed", "failure", t0)
	app := checkRun(14, "Another app", "completed", "failure", t0)
	push.SuiteID, publish.SuiteID, running.SuiteID, submission.SuiteID, future.SuiteID, app.SuiteID = 20, 21, 22, 23, 24, 25
	reader.results[callback] = reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{push, publish, running, submission, future, app}}
	reader.runs[callback] = reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 20, Event: "push"}, {CheckSuiteID: 21, Event: "workflow_run"}, {CheckSuiteID: 22, Event: "workflow_run"}, {CheckSuiteID: 23, Event: "dynamic"}, {CheckSuiteID: 24, Event: "some_future_event"}}}
	reader.heads["develop"] = callback
	_ = m.Check(t.Context())
	if got := branchIssues(); len(got) != 1 || got[subject+"/resolved"].State != "resolved" {
		t.Fatal("workflow_run callback reopened the issue", got)
	}
	// Unwatching a red branch clears its issue too.
	reader.heads["main"] = red
	_ = m.Check(t.Context())
	if got := branchIssues(); got["branch_ci_failed:"+game+" main/open"].State != "open" || !strings.Contains(detail(game+" main"), "Last green "+green[:12]) {
		t.Fatal("main not alerted", got)
	}
	assertCoordinator(1, 3, "Smoke Gate")
	if w := f.do(http.MethodPut, "/api/v1/projects/"+game+"/settings/"+settingsmodel.WatchedBranches, f.admin, "", map[string]any{"scope": "project", "expected_revision": 1, "value": "develop"}); w.Code != http.StatusOK {
		t.Fatal("replace", w.Code, w.Body.String())
	}
	assertCoordinator(0, 3, "")
	_ = m.Check(t.Context())
	if got := branchIssues(); got["branch_ci_failed:"+game+" main/resolved"].State != "resolved" {
		t.Fatal("unwatched branch kept its issue", got)
	}
	setCoordinator(f.home, f.operator, "quiet")
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/settings/"+settingsmodel.WatchedBranches, f.admin, "", map[string]any{"scope": "project", "expected_revision": 0, "value": "main"}); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	opened = countNotices()
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	// An operator holding the home project's coordinator role gets one notice:
	// the owned condition's, not a coordinator feed copy.
	var duplicate int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_branch_notices WHERE project_id=?`, f.home).Scan(&duplicate); err != nil || duplicate != 0 || countNotices() != opened {
		t.Fatalf("operator routing lost precedence: coordinator copies=%d error=%v", duplicate, err)
	}
	owned := 0
	for _, body := range pending(t, f.store, f.operator) {
		if strings.Contains(body, "this project's coordinator") {
			owned++
		}
	}
	if owned != 1 {
		t.Fatal("home branch notices", owned)
	}
	// A project with no coordinator has nobody to own it, so its red branch stays
	// an operator issue: someone must see it.
	tool := f.create("/api/v1/projects", map[string]any{"name": "Tool", "repository": "example/tool", "watched_branches": []string{"main"}})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=43 WHERE id=?", tool); err != nil {
		t.Fatal(err)
	}
	_ = m.Check(t.Context())
	if project, recipient := owner(tool + " main"); project != "" || recipient != "" || detail(tool+" main") == "" || countNotices() != opened+1 {
		t.Fatal("coordinator-less project not an operator issue", project, recipient, countNotices()-opened)
	}
}

// movingBranches moves one branch's head when another branch is read, as a
// push landing during a pass would.
type movingBranches struct {
	*fakeBranches
	when, branch, to string
}

func (m *movingBranches) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	head, err := m.fakeBranches.BranchHead(ctx, repo, branch)
	if branch == m.when && m.to != "" {
		m.heads[m.branch], m.to = m.to, ""
	}
	return head, err
}

// A branch that moves while a later branch is read keeps its issue as it
// was: its verdict was for a head that is no longer the branch tip. The next
// pass judges the new head.
func TestWatchedBranchCIDropsVerdictOfABranchThatMovedDuringThePass(t *testing.T) {
	f := setup(t)
	f.route()
	game := f.create("/api/v1/projects", map[string]any{"name": "Game", "repository": "example/game", "watched_branches": []string{"main", "develop"}})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", game); err != nil {
		t.Fatal(err)
	}
	green, red := strings.Repeat("a", 40), strings.Repeat("b", 40)
	t0 := time.Now().UTC().Add(-time.Hour)
	reader := &movingBranches{fakeBranches: &fakeBranches{heads: map[string]string{"main": red, "develop": green}, results: map[string]reviewprovider.CIResultInventory{
		green: {Checks: []reviewprovider.CICheckRun{checkRun(1, "Validation", "completed", "success", t0)}},
		red:   {Checks: []reviewprovider.CICheckRun{checkRun(2, "Validation", "completed", "failure", t0)}},
	}, runs: map[string]reviewprovider.ActionsHeadInventory{}}, when: "develop", branch: "main", to: green}
	for _, head := range []string{green, red} {
		reader.runs[head] = reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, Event: "push"}}}
	}
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: time.Now, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader }})
	open := func() int {
		var n int
		_ = f.store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'`, game+" main").Scan(&n)
		return n
	}
	_ = m.Check(t.Context())
	if open() != 0 {
		t.Fatal("a red verdict for a head main had already moved past opened an issue")
	}
	// Main is now stably green; red again and stable, it alerts.
	reader.heads["main"] = red
	_ = m.Check(t.Context())
	if open() != 1 {
		t.Fatal("a stable red head did not alert")
	}
	// A green verdict whose head moved does not clear the issue either.
	reader.when, reader.branch, reader.to = "develop", "main", red
	reader.heads["main"] = green
	_ = m.Check(t.Context())
	if open() != 1 {
		t.Fatal("a green verdict for a superseded head cleared the issue")
	}
}

// A branch turning red names the newest green commit behind its head, not
// the last head the monitor happened to see green: pushes land faster than
// CI finishes (19 Dec 2026: the alert named 7d947cae while 7ed96a776 had
// passed, two pushes before the red head). Its failed checks are listed
// earliest first, so the one that stopped the rest leads.
func TestWatchedBranchCINamesNewestGreenBehindANewBreak(t *testing.T) {
	f := setup(t)
	f.route()
	game := f.create("/api/v1/projects", map[string]any{"name": "Game", "repository": "example/game", "watched_branches": []string{"develop"}})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", game); err != nil {
		t.Fatal(err)
	}
	seen, unseen, cancelled, red := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	t0 := time.Now().UTC().Add(-time.Hour)
	reader := &fakeBranches{heads: map[string]string{"develop": seen}, results: map[string]reviewprovider.CIResultInventory{
		seen:      {Checks: []reviewprovider.CICheckRun{checkRun(1, "Validation", "completed", "success", t0)}},
		unseen:    {Checks: []reviewprovider.CICheckRun{checkRun(2, "Validation", "completed", "success", t0)}},
		cancelled: {Checks: []reviewprovider.CICheckRun{checkRun(3, "Validation", "completed", "cancelled", t0)}},
		// The source check fails first and stops the race shards after it.
		red: {Checks: []reviewprovider.CICheckRun{checkRun(4, "Go race (0)", "completed", "failure", t0.Add(2*time.Minute)),
			checkRun(5, "Source checks", "completed", "failure", t0.Add(time.Minute))}},
	}, runs: map[string]reviewprovider.ActionsHeadInventory{}, parents: map[string]string{red: cancelled, cancelled: unseen, unseen: seen}}
	for _, head := range []string{seen, unseen, cancelled, red} {
		reader.runs[head] = reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, Event: "push"}}}
	}
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: time.Now, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader }})
	_ = m.Check(t.Context())
	reader.heads["develop"] = red
	_ = m.Check(t.Context())
	var detail string
	_ = f.store.DB().QueryRow(`SELECT detail FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'`, game+" develop").Scan(&detail)
	if !strings.Contains(detail, "red at "+red[:12]+": Source checks, Go race (0) failed.") {
		t.Fatal("want the earliest failure first", detail)
	}
	if !strings.Contains(detail, "Last green "+unseen[:12]) || !strings.Contains(detail, "compare/"+unseen[:12]+"..."+red[:12]) {
		t.Fatal("want the newest green commit behind the break", detail)
	}
}

// cumulativeBranchBudget charges synthetic calls without waiting on a real
// provider or sleep. The monitored branches still get the real shared context.
type cumulativeBranchBudget struct {
	*fakeBranches
	limit, spent time.Duration
	lateRefusal  string
}

func (r *cumulativeBranchBudget) charge(ctx context.Context, duration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.spent += duration
	if r.spent > r.limit {
		return context.DeadlineExceeded
	}
	return nil
}

func (r *cumulativeBranchBudget) BranchHead(ctx context.Context, repository, branch string) (string, error) {
	if err := r.charge(ctx, 4800*time.Millisecond); err != nil {
		r.lateRefusal = branch
		return "", err
	}
	return r.fakeBranches.BranchHead(ctx, repository, branch)
}

func (r *cumulativeBranchBudget) CIResults(ctx context.Context, repository, head string) (reviewprovider.CIResultInventory, error) {
	if err := r.charge(ctx, 8*time.Second); err != nil {
		return reviewprovider.CIResultInventory{}, err
	}
	return r.fakeBranches.CIResults(ctx, repository, head)
}

func (r *cumulativeBranchBudget) ActionsRunsForHead(ctx context.Context, repository string, repositoryID int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	if err := r.charge(ctx, 14*time.Second); err != nil {
		return reviewprovider.ActionsHeadInventory{}, err
	}
	return r.fakeBranches.ActionsRunsForHead(ctx, repository, repositoryID, head)
}

func TestWatchedBranchCIKeepsWarningWhenLateConfirmationExhaustsBudget(t *testing.T) {
	f := setup(t)
	f.route()
	branches := []string{"a", "b", "c", "target"}
	project := f.create("/api/v1/projects", map[string]any{"name": "Game", "repository": "example/game", "watched_branches": branches})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", project); err != nil {
		t.Fatal(err)
	}
	green, red := strings.Repeat("a", 40), strings.Repeat("b", 40)
	t0 := time.Now().UTC().Add(-time.Hour)
	reader := &cumulativeBranchBudget{fakeBranches: &fakeBranches{
		heads: map[string]string{"a": green, "b": green, "c": green, "target": red},
		results: map[string]reviewprovider.CIResultInventory{
			green: {Checks: []reviewprovider.CICheckRun{checkRun(1, "Validation", "completed", "success", t0)}},
			red:   {Checks: []reviewprovider.CICheckRun{checkRun(2, "Validation", "completed", "failure", t0)}},
		},
		runs: map[string]reviewprovider.ActionsHeadInventory{
			green: {Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, Event: "push"}}},
			red:   {Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, Event: "push"}}},
		},
	}, limit: 2 * time.Minute}
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: time.Now, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader.fakeBranches }})
	open := func() int {
		var n int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'`, project+" target").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	_ = m.Check(t.Context())
	if open() != 1 {
		t.Fatal("stable red branch did not open a warning")
	}

	reader.heads["target"] = green
	reader.actionsCalls[green] = 0
	m = instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: time.Now, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader }})
	_ = m.Check(t.Context())
	if reader.actionsCalls[green] != len(branches) || reader.lateRefusal != "target" || reader.spent <= reader.limit || open() != 1 {
		t.Fatalf("expected all initial green inventories and an unconfirmed target: inventories=%d late=%q spent=%v open=%d", reader.actionsCalls[green], reader.lateRefusal, reader.spent, open())
	}
}

func TestWatchedBranchCIKeepsPendingNoticeEvidenceWithoutRollingBackSiblings(t *testing.T) {
	f := setup(t)
	f.route()
	project := f.create("/api/v1/projects", map[string]any{"name": "Branch fixture", "repository": "example/fixture", "watched_branches": []string{"main", "develop"}})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", project); err != nil {
		t.Fatal(err)
	}
	coordinator := f.create("/api/v1/projects/"+project+"/workers", map[string]string{"name": "Coordinator"})
	for suffix, request := range map[string]any{
		"/roles/coordinator":                         map[string]any{"worker_id": coordinator, "expected_revision": 0},
		"/settings/" + settingsmodel.CoordinatorFeed: map[string]any{"scope": "project", "value": "quiet", "expected_revision": 0},
	} {
		w := f.do(http.MethodPut, "/api/v1/projects/"+project+suffix, f.admin, "", request)
		if w.Code != http.StatusOK {
			t.Fatalf("configure fixture: %d %s", w.Code, w.Body.String())
		}
	}
	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	main, develop := strings.Repeat("a", 40), strings.Repeat("b", 40)
	inventory := func(failed ...string) reviewprovider.CIResultInventory {
		red := reviewprovider.CIResultInventory{}
		for i, name := range failed {
			red.Statuses = append(red.Statuses, reviewprovider.CICommitStatus{ID: int64(i + 1), Context: name, State: "failure", UpdatedAt: now})
		}
		return red
	}
	reader := &fakeBranches{
		heads:   map[string]string{"main": main, "develop": develop},
		results: map[string]reviewprovider.CIResultInventory{main: inventory("A"), develop: inventory()},
		runs:    map[string]reviewprovider.ActionsHeadInventory{main: {}, develop: {}},
	}
	monitor := func() *instancehealth.Monitor {
		return instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now },
			LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
				return backuphealth.LocalRecord{}, nil
			},
			BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader }})
	}
	active := func(branch string) string {
		t.Helper()
		var got string
		if err := f.store.DB().QueryRow(`SELECT coalesce(max(checks),'') FROM inbox_branch_notices WHERE project_id=? AND branch=? AND inactive=0`, project, branch).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if err := monitor().Check(t.Context()); err != nil || active("main") != "A" {
		t.Fatalf("initial failure was not delivered: %v", err)
	}
	if _, err := f.store.DB().Exec(`CREATE TRIGGER fixture_branch_notice_refusal BEFORE INSERT ON inbox_branch_notices WHEN NEW.branch='main' BEGIN SELECT RAISE(ABORT,'fixture receipt refused'); END`); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	reader.results[main], reader.results[develop] = inventory("A", "B"), inventory("C")
	if err := monitor().Check(t.Context()); err == nil || !strings.Contains(err.Error(), "pending retry") {
		t.Fatalf("coordinator fault was not reported: %v", err)
	}
	if active("main") != "A" || active("develop") != "C" {
		t.Fatal("failed projection displaced old branch notice or rolled back its healthy sibling")
	}
	var messages int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=? AND body LIKE 'Branch main is red%'`, project).Scan(&messages); err != nil || messages != 1 {
		t.Fatalf("a message committed without its notice: %d, %v", messages, err)
	}
	var open int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject IN (?,?) AND state='open'`, project+" main", project+" develop").Scan(&open); err != nil || open != 2 {
		t.Fatalf("a coordinator fault rolled back verified branch warnings: %d, %v", open, err)
	}
	if _, err := f.store.DB().Exec(`DROP TRIGGER fixture_branch_notice_refusal`); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	reader.results[main] = inventory("A") // B's previously verified row is unavailable now.
	if err := monitor().Check(t.Context()); err != nil || active("main") != "A, B" {
		t.Fatalf("restart plus partial inventory lost the pending evidence: %q, %v", active("main"), err)
	}
	reader.results[main] = reviewprovider.CIResultInventory{Statuses: []reviewprovider.CICommitStatus{{ID: 1, Context: "A", State: "success", UpdatedAt: now}}}
	if err := monitor().Check(t.Context()); err != nil || active("main") != "" {
		t.Fatalf("verified recovery did not retire the branch notice: %v", err)
	}
}
