package reviewprovider

import (
	"testing"
	"time"
)

func TestCIMainJobProjectionDistinguishesQueuedWaitingRunningAndNotObserved(t *testing.T) {
	now := time.Now().UTC()
	run := ActionsHeadRun{ID: 123, WorkflowID: 67, CheckSuiteID: 89, RunNumber: 9, RunAttempt: 2, RepositoryID: 99, Repository: "owner/repo", HeadSHA: candidateMerge, Event: "pull_request", Status: "queued", CreatedAt: now, UpdatedAt: now}
	selector := CIMainJobSelector{WorkflowID: 67, Name: "Smoke"}
	attempt := ActionsAttempt{State: "complete", Repository: run.Repository, RepositoryID: run.RepositoryID, HeadSHA: run.HeadSHA, CheckSuiteID: run.CheckSuiteID, RunID: run.ID, RunNumber: run.RunNumber, WorkflowID: run.WorkflowID, RunAttempt: run.RunAttempt, Event: run.Event, Status: run.Status, ObservedAt: now, Jobs: []ActionsJob{}}
	assert := func(status string, id int64) {
		t.Helper()
		got := projectCIMainJob(run, attempt, selector)
		if got.Status != status || got.JobID != id || got.RunURL != "https://github.com/owner/repo/actions/runs/123" || got.RunID != 123 || got.RunAttempt != 2 || got.Name != "Smoke" {
			t.Fatal(got)
		}
	}
	assert("queued", 0)
	attempt.Jobs = append(attempt.Jobs, ActionsJob{ID: 80, CheckRunID: 81, Name: "Smoke", HeadSHA: run.HeadSHA, Status: "queued"})
	assert("waiting_for_runner", 80)
	run.Status, attempt.Status = "in_progress", "in_progress"
	attempt.Jobs[0].Status, attempt.Jobs[0].StartedAt = "in_progress", now
	assert("running", 80)
	attempt.Jobs[0].Name = "Other job"
	assert("not_observed", 0)
}

func TestCIMainJobObservationUsesExactCurrentProviderAttemptWithoutGateCredit(t *testing.T) {
	f := ciWorkflowFailureFixture(t, "main-job")
	ordinary, err := f.g.ObserveCIGate(t.Context(), ciObservationTarget(), "main")
	if err != nil {
		t.Fatal(err)
	}
	got, failures, err := f.g.ObserveCIGateWithMainJobs(t.Context(), ciObservationTarget(), "main", nil, nil, nil, []CIMainJobSelector{{WorkflowID: 30, Name: "test [linux]"}})
	if err != nil || len(failures) != 0 || len(got.MainJobs) != 1 || got.Actions == nil || got.Actions.HeadSHA != candidateMerge || got.State != ordinary.State || got.Reason != ordinary.Reason {
		t.Fatalf("gate changed or job unavailable: %v; %+v; %+v", err, got.MainJobs, failures)
	}
	job := got.MainJobs[0]
	if job.RunID != 50 || job.RunAttempt != 2 || job.JobID != 70 || job.Status != "running" || job.RunURL != "https://github.com/owner/repo/actions/runs/50" {
		t.Fatal(job)
	}
}
