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
	// A display label is readable but does not identify an exact provider job.
	attempt.Jobs[0].NameDisplayOnly = true
	assert("not_observed", 0)
	attempt.Jobs[0].NameDisplayOnly = false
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

func TestLatestMainJobRunsRanksOnlyEligibleEvents(t *testing.T) {
	in := latestActionsFixture()
	pr := latestActionsRun(70, 30, 1)
	push := latestActionsRun(71, 30, 2)
	push.Event = "push"
	manual := latestActionsRun(72, 30, 3)
	manual.Event = "workflow_dispatch"
	manualOnly := latestActionsRun(73, 40, 1)
	manualOnly.Event = "workflow_dispatch"
	in.Runs = []ActionsHeadRun{manual, pr, manualOnly, push}
	for _, tc := range []struct {
		headOnly bool
		want     ActionsHeadRun
	}{
		{true, pr},
		{false, push},
	} {
		got, err := latestMainJobRuns(in, tc.headOnly, 42, []CIMainJobSelector{{WorkflowID: 30, Name: "Smoke"}})
		if err != nil || len(got.Runs) != 1 || got.Runs[0] != tc.want {
			t.Fatalf("headOnly=%v: got %+v, %v; want %+v", tc.headOnly, got.Runs, err, tc.want)
		}
	}
	ordinary, err := LatestActionsRuns(in)
	if err != nil || len(ordinary.Runs) != 2 || ordinary.Runs[0] != manual || ordinary.Runs[1] != manualOnly {
		t.Fatalf("ordinary selection changed: %+v, %v", ordinary.Runs, err)
	}
	corrupt := manual
	corrupt.ID = 0
	in.Runs[0] = corrupt
	for _, headOnly := range []bool{true, false} {
		got, err := latestMainJobRuns(in, headOnly, 42, []CIMainJobSelector{{WorkflowID: 30, Name: "Smoke"}})
		if err == nil || got.Runs != nil {
			t.Fatalf("headOnly=%v: invalid excluded row gave %+v, %v", headOnly, got, err)
		}
	}
}

func TestLatestMainJobRunsExcludesExplicitlyDifferentPRBeforeRanking(t *testing.T) {
	in := latestActionsFixture()
	own := latestActionsRun(70, 30, 1)
	own.namedPull.number = 42
	other := latestActionsRun(71, 30, 2)
	other.namedPull.number = 43
	in.Runs = []ActionsHeadRun{other, own}
	got, err := latestMainJobRuns(in, true, 42, []CIMainJobSelector{{WorkflowID: 30, Name: "Smoke"}})
	if err != nil || len(got.Runs) != 1 || got.Runs[0] != own {
		t.Fatalf("different PR suppressed the correct run: %+v, %v", got.Runs, err)
	}
	ordinary, err := LatestActionsRuns(in)
	if err != nil || len(ordinary.Runs) != 1 || ordinary.Runs[0] != other {
		t.Fatalf("ordinary selection changed: %+v, %v", ordinary.Runs, err)
	}
	in.Runs[0].namedPull = namedRunPull{}
	fallback, err := latestMainJobRuns(in, true, 42, []CIMainJobSelector{{WorkflowID: 30, Name: "Smoke"}})
	if err != nil || len(fallback.Runs) != 1 || fallback.Runs[0].ID != other.ID {
		t.Fatalf("absent attribution no longer falls back: %+v, %v", fallback.Runs, err)
	}
}

func TestLatestMainJobRunsUsesExplicitAssociationWithoutChangingOrdinaryRanking(t *testing.T) {
	for _, tt := range []struct {
		name, payload string
		wantID        int64
		wantError     bool
	}{
		{"missing", "", 71, false},
		{"empty", "[]", 71, false},
		{"target", `[{"number":42}]`, 71, false},
		{"foreign", `[{"number":43}]`, 70, false},
		{"multiple foreign", `[{"number":43},{"number":44}]`, 70, false},
		{"mixed", `[{"number":42},{"number":43}]`, 70, false},
		{"unknown", `[{"number":null}]`, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := latestActionsFixture()
			own := latestActionsRun(70, 30, 1)
			own.mainJobPull = 42
			newest := latestActionsRun(71, 30, 2)
			newest.mainJobPull = mainJobPullAssociation(githubActionsRun{Event: "pull_request", pullRequests: []byte(tt.payload)})
			in.Runs = []ActionsHeadRun{own, newest}
			got, err := latestMainJobRuns(in, true, 42, []CIMainJobSelector{{WorkflowID: 30, Name: "Smoke"}})
			if tt.wantError {
				if err == nil || len(got.Runs) != 0 {
					t.Fatalf("unknown association supplied evidence: %+v, %v", got.Runs, err)
				}
			} else if err != nil || len(got.Runs) != 1 || got.Runs[0].ID != tt.wantID {
				t.Fatalf("informational ranking: %+v, %v", got.Runs, err)
			}
			ordinary, err := LatestActionsRuns(in)
			if err != nil || len(ordinary.Runs) != 1 || ordinary.Runs[0].ID != newest.ID {
				t.Fatalf("ordinary ranking changed: %+v, %v", ordinary.Runs, err)
			}
		})
	}
}

func TestLatestMainJobRunsChecksUnknownAssociationOnlyForRequestedWorkflows(t *testing.T) {
	in := latestActionsFixture()
	own := latestActionsRun(70, 40, 1)
	own.mainJobPull = 42
	unknown := latestActionsRun(71, 30, 2)
	unknown.mainJobPull = mainJobPullUnknown
	in.Runs = []ActionsHeadRun{unknown, own}
	selectors := []CIMainJobSelector{{WorkflowID: 40, Name: "Smoke"}}
	got, err := latestMainJobRuns(in, true, 42, selectors)
	if err != nil || len(got.Runs) != 2 || got.Runs[1] != own {
		t.Fatalf("unrelated attribution suppressed the selected run: %+v, %v", got.Runs, err)
	}
	in.Runs[0].WorkflowID = 40
	if got, err := latestMainJobRuns(in, true, 42, selectors); err == nil || len(got.Runs) != 0 {
		t.Fatalf("newer unknown run in requested workflow allowed fallback: %+v, %v", got.Runs, err)
	}
	in.Runs[0].WorkflowID, in.Runs[0].ID = 30, 0
	if got, err := latestMainJobRuns(in, true, 42, selectors); err == nil || len(got.Runs) != 0 {
		t.Fatalf("unrelated malformed run avoided structural validation: %+v, %v", got.Runs, err)
	}
}

func TestCIMainJobProjectionPinsAttemptAndNeverInfersJobSuccess(t *testing.T) {
	now := time.Now().UTC()
	run := ActionsHeadRun{ID: 123, WorkflowID: 67, CheckSuiteID: 89, RunNumber: 9, RunAttempt: 2, RepositoryID: 99, Repository: "owner/repo", HeadSHA: candidateMerge, Event: "pull_request", Status: "in_progress", CreatedAt: now, UpdatedAt: now}
	selector := CIMainJobSelector{WorkflowID: 67, Name: "Smoke"}
	job := ActionsJob{ID: 80, CheckRunID: 81, Name: "Smoke", HeadSHA: run.HeadSHA, Status: "completed", StartedAt: now, CompletedAt: now}
	for _, tc := range []struct {
		name, conclusion, status string
		staleAttempt, duplicate  bool
		jobID                    int64
	}{
		{name: "successful completed job", conclusion: "success", status: "completed", jobID: 80},
		{name: "failed completed job", conclusion: "failure", status: "completed", jobID: 80},
		{name: "canceled completed job", conclusion: "cancelled", status: "completed", jobID: 80},
		{name: "earlier attempt same run", conclusion: "success", staleAttempt: true, status: "not_observed"},
		{name: "two jobs with the same exact name", conclusion: "success", duplicate: true, status: "not_observed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job.Conclusion = tc.conclusion
			attempt := ActionsAttempt{State: "complete", Repository: run.Repository, RepositoryID: run.RepositoryID, HeadSHA: run.HeadSHA,
				CheckSuiteID: run.CheckSuiteID, RunID: run.ID, RunNumber: run.RunNumber, WorkflowID: run.WorkflowID,
				RunAttempt: run.RunAttempt, Event: run.Event, Status: run.Status, ObservedAt: now, Jobs: []ActionsJob{job}}
			if tc.staleAttempt {
				attempt.RunAttempt--
			}
			if tc.duplicate {
				other := job
				other.ID, other.CheckRunID = 82, 83
				attempt.Jobs = append(attempt.Jobs, other)
			}
			got := projectCIMainJob(run, attempt, selector)
			if got.Status != tc.status || got.JobID != tc.jobID || got.RunID != run.ID || got.RunAttempt != run.RunAttempt || got.CIMainJobSelector != selector {
				t.Fatalf("unexpected informational job projection: %+v", got)
			}
		})
	}
}
