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

// rerunBranch is one push run at a chosen attempt. The check feed keeps every
// attempt's rows under one suite, as GitHub's does.
type rerunBranch struct {
	*fakeBranches
	attempt            int64
	status, conclusion string
	jobs               []reviewprovider.ActionsJob
	reads              int
}

func (r *rerunBranch) ActionsRunsForHead(ctx context.Context, repo string, repoID int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	row, err := r.fakeBranches.ActionsRunsForHead(ctx, repo, repoID, head)
	if err == nil {
		row.Runs[0].RunAttempt, row.Runs[0].Status, row.Runs[0].Conclusion = r.attempt, r.status, r.conclusion
	}
	return row, err
}

func (r *rerunBranch) ActionsRunAttempt(_ context.Context, run reviewprovider.ActionsHeadRun) (reviewprovider.ActionsAttempt, error) {
	r.reads++
	return reviewprovider.ActionsAttempt{State: "complete", RunID: run.ID, RunAttempt: r.attempt, Status: r.status, Conclusion: r.conclusion, Jobs: r.jobs}, nil
}

// main at 200be49f663e, 23 Dec 2026: its Mac job never got a machine, the
// branch was called red, and the alert outlived the rerun that passed on the
// same commit. The verdict follows the newest attempt, a missing machine alone
// is no verdict, and a finished attempt's jobs are read only once.
func TestWatchedBranchFollowsReruns(t *testing.T) {
	for _, branch := range []string{"main", "develop"} {
		t.Run(branch, func(t *testing.T) {
			f := setup(t)
			f.route()
			project := f.create("/api/v1/projects", map[string]any{"name": "Game", "repository": "example/game", "watched_branches": []string{branch}})
			if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", project); err != nil {
				t.Fatal(err)
			}
			head := strings.Repeat("a", 40)
			t0 := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
			job := func(name, conclusion string, from, to int) reviewprovider.ActionsJob {
				return reviewprovider.ActionsJob{CheckRunID: int64(100 + from), Name: name, Status: "completed", Conclusion: conclusion,
					StartedAt: t0.Add(time.Duration(from) * time.Minute), CompletedAt: t0.Add(time.Duration(to) * time.Minute)}
			}
			mac := job("Mac smoke", "cancelled", 0, 15)
			mac.NoRunner = true
			lost := []reviewprovider.ActionsJob{job("Unit", "success", 1, 20), mac, job("validate", "failure", 21, 22)}
			reader := &rerunBranch{fakeBranches: &fakeBranches{
				heads:   map[string]string{branch: head},
				results: map[string]reviewprovider.CIResultInventory{},
				runs:    map[string]reviewprovider.ActionsHeadInventory{head: {Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, Event: "push"}}}},
			}}
			step := func(name string, attempt int64, status, conclusion string, jobs []reviewprovider.ActionsJob, want string, reads int) {
				t.Helper()
				if attempt != reader.attempt {
					feed := reader.results[head]
					for _, j := range jobs {
						feed.Checks = append(feed.Checks, reviewprovider.CICheckRun{ID: attempt*1000 + j.CheckRunID, SuiteID: 1, Name: j.Name, Status: j.Status, Conclusion: j.Conclusion, StartedAt: j.StartedAt, CompletedAt: j.CompletedAt})
					}
					reader.results[head] = feed
				}
				reader.attempt, reader.status, reader.conclusion, reader.jobs, reader.reads = attempt, status, conclusion, jobs, 0
				_ = monitor(f, reader, t0).Check(t.Context())
				var got string
				if err := f.store.DB().QueryRow(`SELECT coalesce(max(detail),'') FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open'`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if (want == "") != (got == "") || !strings.Contains(got, want) || reader.reads != reads {
					t.Fatalf("%s: alert %q after %d job reads; want %q after %d", name, got, reader.reads, want, reads)
				}
			}
			step("only a machine was missing", 1, "completed", "failure", lost, "", 1)
			step("rerun passed", 2, "completed", "success", []reviewprovider.ActionsJob{job("Mac smoke", "success", 40, 45)}, "", 0)

			unit := []reviewprovider.ActionsJob{job("Unit", "failure", 50, 55), job("Lint", "success", 50, 51)}
			step("rerun failed", 3, "completed", "failure", unit, "Unit failed", 1)
			step("next rerun going", 4, "in_progress", "", nil, "Unit failed", 0)
			step("next rerun only lacked a machine", 4, "completed", "failure", lost, "Unit failed", 1)
			step("rerun passed on the same commit", 5, "completed", "success", nil, "", 0)
		})
	}
}

func monitor(f *fixture, reader instancehealth.BranchCIReader, now time.Time) *instancehealth.Monitor {
	return instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now },
		LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			return backuphealth.LocalRecord{}, nil
		},
		BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader }})
}

// A branch that stays red after a rerun costs no job read on later checks.
func TestWatchedBranchReadsARerunOnce(t *testing.T) {
	f := setup(t)
	f.route()
	project := f.create("/api/v1/projects", map[string]any{"name": "Game", "repository": "example/game", "watched_branches": []string{"main"}})
	if _, err := f.store.DB().Exec("UPDATE projects SET github_repository_id=42 WHERE id=?", project); err != nil {
		t.Fatal(err)
	}
	head, now := strings.Repeat("a", 40), time.Now().UTC()
	reader := &rerunBranch{attempt: 2, status: "completed", conclusion: "failure",
		jobs: []reviewprovider.ActionsJob{{CheckRunID: 2, Name: "Unit", Status: "completed", Conclusion: "failure", StartedAt: now, CompletedAt: now}},
		fakeBranches: &fakeBranches{heads: map[string]string{"main": head},
			results: map[string]reviewprovider.CIResultInventory{head: {Checks: []reviewprovider.CICheckRun{checkRun(1, "Unit", "completed", "failure", now)}}},
			runs:    map[string]reviewprovider.ActionsHeadInventory{head: {Runs: []reviewprovider.ActionsHeadRun{{CheckSuiteID: 1, Event: "push"}}}}}}
	m := monitor(f, reader, now)
	for range 3 {
		_ = m.Check(t.Context())
	}
	if reader.reads != 1 {
		t.Fatal("job reads", reader.reads)
	}
}
