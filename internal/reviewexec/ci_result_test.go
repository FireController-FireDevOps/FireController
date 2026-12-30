package reviewexec

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func headCIRun(id, workflow int64, status, conclusion string, minute int) reviewprovider.ActionsHeadRun {
	return reviewprovider.ActionsHeadRun{ID: id, WorkflowID: workflow, RunAttempt: 1, Event: "pull_request", Status: status, Conclusion: conclusion,
		CreatedAt: time.Date(2026, 12, 22, 4, minute, 0, 0, time.UTC)}
}

func headCIObservation(state string, checks []reviewprovider.RequiredCIAssessmentCheck, runs ...reviewprovider.ActionsHeadRun) reviewprovider.CIObservation {
	head := strings.Repeat("a", 40)
	return reviewprovider.CIObservation{
		Target:     reviewprovider.CITarget{HeadSHA: head},
		State:      state,
		Authority:  reviewprovider.RequiredCheckAuthority{State: "complete"},
		Assessment: reviewprovider.RequiredCIAssessment{State: state, Checks: checks},
		Actions:    &reviewprovider.ActionsHeadInventory{HeadSHA: head, Runs: runs},
	}
}

// FireController's own PRs: main also requires the review gate and an ancestry
// report, and stack PRs lack validate, so only the head's own runs say whether
// CI finished (22 Dec 2026: no CI message ever arrived).
func TestSettledHeadCIOnIntegrationProjects(t *testing.T) {
	checks := []reviewprovider.RequiredCIAssessmentCheck{
		{Context: "validate", AppID: actionsAppID, State: "unproven", Reason: "ci_required_check_missing"},
		{Context: reviewprovider.MergeGateContext, AppID: 7, State: "pending", StatusID: 1},
		{Context: "Develop contains head", AppID: actionsAppID, State: "failed", StatusID: 2},
	}
	for _, tc := range []struct {
		name string
		runs []reviewprovider.ActionsHeadRun
		want headCIResult
	}{
		{"nothing ran yet", nil, headCIResult{}},
		{"passed", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "success", 0)}, headCIResult{State: "success"}},
		{"failed", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "failure", 0)}, headCIResult{State: "failure"}},
		{"failed while another workflow runs is not settled", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "failure", 0), headCIRun(2, 2, "in_progress", "", 0)}, headCIResult{}},
		{"new run fails after a pass", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "success", 0), headCIRun(2, 1, "completed", "failure", 9)}, headCIResult{State: "failure", Unchanged: true}},
		{"new run fails after a failure", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "failure", 0), headCIRun(2, 1, "completed", "failure", 9)}, headCIResult{State: "failure"}},
		{"one real failure among reruns", []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "success", 0), headCIRun(2, 1, "completed", "failure", 9), headCIRun(3, 2, "completed", "failure", 9)}, headCIResult{State: "failure"}},
	} {
		if got := settledHeadCI(headCIObservation("unproven", checks, tc.runs...), true); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	manual := headCIRun(1, 1, "completed", "failure", 0)
	manual.RunAttempt = 2
	if got := settledHeadCI(headCIObservation("unproven", checks, headCIRun(3, 1, "completed", "success", -5), manual), true); got != (headCIResult{State: "failure"}) {
		t.Error("a manual rerun that fails is a real failure", got)
	}
}

func TestSettledHeadCIOnRequiredChecks(t *testing.T) {
	check := func(name, state string, run int64) reviewprovider.RequiredCIAssessmentCheck {
		return reviewprovider.RequiredCIAssessmentCheck{Context: name, State: state, CheckRunID: run, RunID: run}
	}
	gate := reviewprovider.RequiredCIAssessmentCheck{Context: reviewprovider.MergeGateContext, State: "pending", StatusID: 1}
	runs := []reviewprovider.ActionsHeadRun{headCIRun(1, 1, "completed", "success", 0), headCIRun(2, 1, "completed", "failure", 9), headCIRun(3, 2, "in_progress", "", 0)}
	for _, tc := range []struct {
		name, state string
		checks      []reviewprovider.RequiredCIAssessmentCheck
		want        headCIResult
	}{
		{"passed", "satisfied", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "satisfied", 1)}, headCIResult{State: "success"}},
		{"passed with the review gate open", "pending", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "satisfied", 1), gate}, headCIResult{State: "success"}},
		{"only the review gate is required", "pending", []reviewprovider.RequiredCIAssessmentCheck{gate}, headCIResult{}},
		{"a downgraded read proves nothing", "unproven", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "satisfied", 1)}, headCIResult{}},
		{"failed while another required check runs", "failed", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "failed", 9), check("Unit", "pending", 3)}, headCIResult{}},
		{"failed; optional workflow still running", "failed", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "failed", 9), check("Unit", "satisfied", 1)}, headCIResult{State: "failure"}},
		{"failed without a code change", "failed", []reviewprovider.RequiredCIAssessmentCheck{check("Smoke", "failed", 2)}, headCIResult{State: "failure", Unchanged: true}},
	} {
		if got := settledHeadCI(headCIObservation(tc.state, tc.checks, runs...), false); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// A failed ancestry report must not end a CI wait while the head's own runs
// are still going (#223, 22 Dec 2026). A failed check run still ends it.
func TestCIWatchHoldsOnlyAnEarlyReport(t *testing.T) {
	report := reviewprovider.RequiredCIAssessmentCheck{Context: "Develop contains head", AppID: actionsAppID, State: "failed", StatusID: 2}
	external := reviewprovider.RequiredCIAssessmentCheck{Context: "ci/external", State: "failed", StatusID: 3}
	job := reviewprovider.RequiredCIAssessmentCheck{Context: "validate", AppID: actionsAppID, State: "failed", CheckRunID: 4}
	running, done := headCIRun(1, 1, "in_progress", "", 0), headCIRun(1, 1, "completed", "success", 0)
	for _, tc := range []struct {
		name   string
		checks []reviewprovider.RequiredCIAssessmentCheck
		run    reviewprovider.ActionsHeadRun
		want   bool
	}{
		{"report while CI runs", []reviewprovider.RequiredCIAssessmentCheck{report}, running, true},
		{"report after CI finished", []reviewprovider.RequiredCIAssessmentCheck{report}, done, false},
		{"external CI status", []reviewprovider.RequiredCIAssessmentCheck{external}, running, false},
		{"failed job", []reviewprovider.RequiredCIAssessmentCheck{report, job}, running, false},
	} {
		if got := ciWatchHoldsEarlyReport(headCIObservation("failed", tc.checks, tc.run)); got != tc.want {
			t.Errorf("%s: held %v, want %v", tc.name, got, tc.want)
		}
	}
}

type runAttemptReader map[int64]reviewprovider.ActionsAttempt

func (r runAttemptReader) ActionsRunAttempt(_ context.Context, run reviewprovider.ActionsHeadRun) (reviewprovider.ActionsAttempt, error) {
	attempt, ok := r[run.ID]
	if !ok {
		return attempt, errors.New("synthetic read failure")
	}
	return attempt, nil
}

func ranJobs(attempt int64, jobs ...reviewprovider.ActionsJob) reviewprovider.ActionsAttempt {
	return reviewprovider.ActionsAttempt{State: "complete", Status: "completed", RunAttempt: attempt, Jobs: jobs}
}

// #45, 23 Dec 2026: a Mac job that never got a machine was called a CI failure
// while its rerun was starting. Any job that really failed still counts.
func TestJobsWithoutMachine(t *testing.T) {
	passed := reviewprovider.ActionsJob{Name: "Unit", Conclusion: "success"}
	mac := reviewprovider.ActionsJob{Name: "Native smoke (macos-latest)", Conclusion: "cancelled", NoRunner: true}
	broken := reviewprovider.ActionsJob{Name: "Lint", Conclusion: "failure"}
	stopped := reviewprovider.ActionsJob{Name: "Build", Conclusion: "cancelled"}
	ended := time.Date(2026, 12, 23, 5, 9, 44, 0, time.UTC)
	summary := func(minutes int) reviewprovider.ActionsJob {
		return reviewprovider.ActionsJob{Name: "validate", Conclusion: "failure", StartedAt: ended.Add(time.Duration(minutes) * time.Minute)}
	}
	passed.CompletedAt, mac.CompletedAt = ended.Add(-2*time.Minute), ended.Add(-5*time.Minute)
	run := headCIRun(1, 1, "completed", "failure", 0)
	run.UpdatedAt = ended
	other := headCIRun(2, 2, "completed", "failure", 0)
	other.UpdatedAt = ended
	cancelled := run
	cancelled.Conclusion = "cancelled"
	skipped := headCIRun(3, 3, "completed", "skipped", 0)
	soon, late := ended.Add(time.Minute), ended.Add(rerunGrace)
	for _, tc := range []struct {
		name   string
		runs   []reviewprovider.ActionsHeadRun
		reader any
		now    time.Time
		names  int
		wait   bool
	}{
		{"just ended", []reviewprovider.ActionsHeadRun{run, skipped}, runAttemptReader{1: ranJobs(1, passed, mac)}, soon, 1, true},
		{"left unfinished", []reviewprovider.ActionsHeadRun{run, skipped}, runAttemptReader{1: ranJobs(1, passed, mac)}, late, 1, false},
		{"a job failed as well", []reviewprovider.ActionsHeadRun{run}, runAttemptReader{1: ranJobs(1, mac, broken)}, soon, 0, false},
		{"a job was stopped on its machine as well", []reviewprovider.ActionsHeadRun{run}, runAttemptReader{1: ranJobs(1, mac, stopped)}, soon, 0, false},
		{"a summary job failed because of it", []reviewprovider.ActionsHeadRun{run}, runAttemptReader{1: ranJobs(1, passed, mac, summary(-1))}, late, 1, false},
		{"a job failed while others still ran", []reviewprovider.ActionsHeadRun{run}, runAttemptReader{1: ranJobs(1, passed, mac, summary(-3))}, soon, 0, false},
		{"two late jobs failed", []reviewprovider.ActionsHeadRun{run}, runAttemptReader{1: ranJobs(1, passed, mac, summary(-1), summary(-1))}, soon, 0, false},
		{"another workflow failed as well", []reviewprovider.ActionsHeadRun{run, other}, runAttemptReader{1: ranJobs(1, mac), 2: ranJobs(1, broken)}, soon, 0, false},
		{"rerun started since", []reviewprovider.ActionsHeadRun{run}, runAttemptReader{1: ranJobs(2, passed)}, late, 0, true},
		{"whole run canceled", []reviewprovider.ActionsHeadRun{cancelled}, runAttemptReader{1: ranJobs(1, mac)}, soon, 0, false},
		{"jobs unreadable", []reviewprovider.ActionsHeadRun{run}, runAttemptReader{}, soon, 0, false},
		{"reader cannot tell", []reviewprovider.ActionsHeadRun{run}, nil, soon, 0, false},
	} {
		var checks []reviewprovider.RequiredCIAssessmentCheck
		for _, r := range tc.runs {
			if r.Conclusion != "skipped" {
				checks = append(checks, reviewprovider.RequiredCIAssessmentCheck{Context: "check", AppID: actionsAppID, State: "failed", CheckRunID: r.ID, RunID: r.ID})
			}
		}
		for _, integration := range []bool{true, false} {
			names, wait := jobsWithoutMachine(t.Context(), tc.reader, headCIObservation("failed", checks, tc.runs...), integration, tc.now)
			if len(names) != tc.names || wait != tc.wait {
				t.Errorf("%s (integration %v): %v, wait %v", tc.name, integration, names, wait)
			}
		}
	}
}

type missingMachineReader struct {
	sourceCITestReader
	runAttemptReader
}

// The whole path: nothing while the run may still be rerun, a message once it
// is left unfinished, and the pass after a late rerun.
func TestLifecycleHoldsAMissingMachineMessage(t *testing.T) {
	f, s, clock := lifecycleFixture(t)
	run := headCIRun(5, 1, "completed", "failure", 0)
	run.CreatedAt, run.UpdatedAt = clock.Now(), clock.Now()
	run.CheckSuiteID, run.RunNumber, run.RepositoryID, run.HeadSHA = 4, 7, 801, strings.Repeat("a", 40)
	state := "failed"
	mux := http.NewServeMux()
	opvars.Register(mux, f.store)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+attemptProject+"/settings/"+settingsmodel.IntegrationBranch, strings.NewReader(`{"scope":"project","value":"develop","expected_revision":0}`))
	req.Header.Set("Authorization", "Bearer "+f.admin)
	req.Header.Set("Idempotency-Key", "missing-machine-branch")
	w := httptest.NewRecorder()
	if mux.ServeHTTP(w, req); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	r := &missingMachineReader{runAttemptReader: runAttemptReader{5: ranJobs(1, reviewprovider.ActionsJob{Name: "Native smoke (macos-latest)", Conclusion: "cancelled", NoRunner: true})}}
	r.pull = func(context.Context, string, int64) (reviewprovider.Pull, error) { return lifecyclePull(2), nil }
	r.ci = func(_ context.Context, target reviewprovider.CITarget) (reviewprovider.CIObservation, error) {
		o := sourceCITestObservation(target, state)
		current := run
		current.Repository = target.Repository
		o.Actions.Runs = []reviewprovider.ActionsHeadRun{current}
		o.Assessment, _ = reviewprovider.AssessRequiredCI(o.Authority, *o.Results, *o.Actions, o.Attempts)
		o.State, o.Reason = o.Assessment.State, o.Assessment.Reason
		return o, nil
	}
	sent := func() (kinds string) {
		t.Helper()
		if err := f.store.DB().QueryRow(`SELECT coalesce(group_concat(result,' '),'') FROM (SELECT result FROM review_ci_results WHERE pull_number=2 ORDER BY sent_at)`).Scan(&kinds); err != nil {
			t.Fatal(err)
		}
		return kinds
	}
	lifecycleTick(t, f, s, r)
	if got := sent(); got != "" || r.ciCalls.Load() == 0 {
		t.Fatal("told before the rerun had a chance", got, r.ciCalls.Load())
	}
	clock.Add(rerunGrace + time.Minute)
	lifecycleTick(t, f, s, r)
	if got := sent(); got != "failure_unchanged" {
		t.Fatal("a run left unfinished stayed quiet", got)
	}
	state, run.Conclusion, run.RunAttempt = "satisfied", "success", 2
	clock.Add(rerunGrace)
	lifecycleTick(t, f, s, r)
	if got := sent(); got != "failure_unchanged success" {
		t.Fatal("the rerun's pass was not announced", got)
	}
}
