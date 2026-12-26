package instancehealth_test

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Each failing scheduled workflow has one issue, told once to the project's
// coordinator, that later failures keep and only a real pass, disabling the
// workflow or a retired schedule clears.
func TestScheduledWorkflowFailureAlertsTheCoordinatorOnce(t *testing.T) {
	f := setup(t)
	f.route()
	game := f.create("/api/v1/projects", map[string]any{"name": "Game", "repository": "example/game", "watched_branches": []string{"develop"}})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", game); err != nil {
		t.Fatal(err)
	}
	coordinator := f.create("/api/v1/projects/"+game+"/workers", map[string]string{"name": "Coordinator"})
	for path, body := range map[string]map[string]any{
		"/roles/coordinator":                         {"worker_id": coordinator, "expected_revision": 0},
		"/settings/" + settingsmodel.CoordinatorFeed: {"scope": "project", "value": "quiet", "expected_revision": 0},
	} {
		if w := f.do(http.MethodPut, "/api/v1/projects/"+game+path, f.admin, "", body); w.Code != http.StatusOK {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	now := time.Now().UTC()
	head := strings.Repeat("a", 40)
	reader := &fakeBranches{heads: map[string]string{"develop": head},
		results: map[string]reviewprovider.CIResultInventory{head: {Checks: []reviewprovider.CICheckRun{checkRun(1, "Validation", "completed", "success", now)}}},
		runs:    map[string]reviewprovider.ActionsHeadInventory{head: {Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, Event: "push"}}}},
		settled: map[string]bool{"off.yml": true}}
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
		return backuphealth.LocalRecord{}, nil
	}, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader }})
	run := func(file, status, conclusion string, age time.Duration) reviewprovider.ScheduledRun {
		return reviewprovider.ScheduledRun{RunNumber: 1, Name: "Weekly " + file, File: file, Status: status, Conclusion: conclusion, CreatedAt: now.Add(-age), Link: "https://github.example/run"}
	}
	const day = 24 * time.Hour
	check := func(complete bool, runs ...reviewprovider.ScheduledRun) (open []string) {
		t.Helper()
		reader.scheduled = map[string]reviewprovider.ScheduledRunPage{"develop": {Runs: runs, Complete: complete}}
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.State == "open" {
				open = append(open, strings.TrimPrefix(issue.Subject, game+" develop "))
			}
		}
		return open
	}
	told := func() (n int) {
		for _, body := range pending(t, f.store, coordinator) {
			if strings.Contains(body, "scheduled workflow Weekly scan.yml failed on develop") {
				n++
			}
		}
		return n
	}
	operator := len(pending(t, f.store, f.operator))
	// A disabled workflow, a schedule that ended and a cancelled run after a
	// pass stay quiet.
	open := check(true, run("scan.yml", "completed", "failure", day), run("off.yml", "completed", "failure", day),
		run("ok.yml", "completed", "cancelled", day), run("ok.yml", "completed", "success", 8*day), run("gone.yml", "completed", "failure", 40*day))
	if len(open) != 1 || open[0] != "scan.yml" || told() != 1 || len(pending(t, f.store, f.operator)) != operator {
		t.Fatal("first failure", open, told())
	}
	// The next weekly failure is the same alert, a skipped run says nothing, a
	// running one waits, and frequent schedules may hide the workflow.
	for name, runs := range map[string][]reviewprovider.ScheduledRun{
		"failed again": {run("scan.yml", "completed", "failure", 0), run("scan.yml", "completed", "failure", 7*day)},
		"skipped":      {run("scan.yml", "completed", "skipped", 0), run("scan.yml", "completed", "failure", 7*day)},
		"running":      {run("scan.yml", "in_progress", "", 0), run("scan.yml", "completed", "success", 7*day)},
		"off the page": {run("busy.yml", "completed", "success", time.Minute)},
	} {
		if open = check(name != "off the page", runs...); len(open) != 1 || open[0] != "scan.yml" || told() != 1 {
			t.Fatal(name, open, told())
		}
	}
	// Reminders are daily and end after three.
	for range 6 {
		now = now.Add(25 * time.Hour)
		check(true, run("scan.yml", "completed", "failure", 0))
	}
	var reminders int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE recipient_worker_id=? AND body LIKE '%scheduled workflow%'`, coordinator).Scan(&reminders); err != nil || reminders != 4 {
		t.Fatal("want one opening and three reminders", reminders, err)
	}
	if open = check(true, run("scan.yml", "completed", "success", 0), run("scan.yml", "completed", "failure", 7*day)); len(open) != 0 {
		t.Fatal("a pass left it open", open)
	}
	if open = check(true, run("scan.yml", "completed", "timed_out", 0)); len(open) != 1 {
		t.Fatal("a new failure did not reopen", open)
	}
	reader.settled["scan.yml"] = true // disabled, or a manual run passed
	if open = check(true, run("scan.yml", "completed", "timed_out", 0)); len(open) != 0 {
		t.Fatal("a settled workflow stayed open", open)
	}
}
