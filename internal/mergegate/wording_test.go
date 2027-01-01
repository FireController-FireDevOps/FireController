package mergegate

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A person reading only GitHub's status must see what a held PR waits for.
// The Mac cases are #236 on 25 Dec 2026, held for hours by a check GitHub had
// no machine for behind "native CI is unproven".
func TestMergeGateNamesWhatCIWaitsFor(t *testing.T) {
	const mac = "Native smoke (macos-latest)"
	start := time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)
	type job = reviewprovider.ActionsJob
	done := func(name, conclusion string) job {
		return job{Name: name, Status: "completed", Conclusion: conclusion, StartedAt: start, CompletedAt: start.Add(time.Minute)}
	}
	after := func(j job) job {
		j.StartedAt, j.CompletedAt = start.Add(2*time.Minute), start.Add(3*time.Minute)
		return j
	}
	noMachine := func(name string) job {
		j := done(name, "cancelled")
		j.NoRunner = true
		return j
	}
	ci := func(state, reason, runStatus string, jobs ...job) func(*reviewprovider.CIObservation) {
		return func(o *reviewprovider.CIObservation) {
			o.State, o.Reason = state, ""
			if state == "unproven" {
				o.Reason = "ci_required_checks_unproven"
			}
			o.Assessment.Checks = []reviewprovider.RequiredCIAssessmentCheck{{Context: "validate", State: state, Reason: reason, RunID: 7}, {Context: "lint", State: "satisfied"}}
			o.Actions = &reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{
				{ID: 7, CheckSuiteID: 70, WorkflowID: 700, Event: "pull_request", Status: runStatus},
				{ID: 8, CheckSuiteID: 80, WorkflowID: 800, Event: "pull_request", Status: "completed"},
			}}
			o.Attempts = []reviewprovider.ActionsAttempt{{State: "complete", RunID: 7, WorkflowID: 700, Jobs: jobs}}
			o.Results = &reviewprovider.CIResultInventory{Checks: []reviewprovider.CICheckRun{
				{SuiteID: 80, Name: "unrelated workflow", Status: "in_progress"}, {SuiteID: 90, Name: "another app", Status: "queued"},
			}}
			for _, j := range jobs {
				o.Results.Checks = append(o.Results.Checks, reviewprovider.CICheckRun{SuiteID: 70, Name: j.Name, Status: j.Status, Conclusion: j.Conclusion})
			}
		}
	}
	running := func(name string) job { return job{Name: name, Status: "in_progress"} }
	queued := func(name string) job { return job{Name: name, Status: "queued"} }
	for name, tc := range map[string]struct {
		ci     func(*reviewprovider.CIObservation)
		want   string
		failed bool
	}{
		"rerun waits for a machine": {ci: ci("unproven", "ci_current_check_missing", "queued", done("build", "success"), queued(mac)),
			want: `waiting for GitHub to find a machine for "Native smoke (macos-latest)"`},
		"first run waits for a machine": {ci: ci("unproven", "ci_required_check_missing", "in_progress", queued(mac)),
			want: `waiting for GitHub to find a machine for "Native smoke (macos-latest)"`},
		"everything waits for machines": {ci: ci("pending", "ci_check_pending", "queued", queued("a"), queued("b"), queued("c")),
			want: "waiting for GitHub to find machines for its CI checks"},
		"no machine came": {ci: ci("failed", "ci_check_failed", "completed", done("build", "success"), noMachine(mac), after(done("validate", "failure"))),
			// A failed job is never read as a consequence of the missing machine.
			want: `"validate" failed`, failed: true},
		"no machine for the required check": {ci: ci("failed", "ci_check_failed", "completed", noMachine("validate")),
			want: `GitHub had no machine for "validate", so it never ran; rerun CI`, failed: true},
		"a real failure beside a missing machine": {ci: ci("failed", "ci_check_failed", "completed", done("build", "failure"), noMachine(mac), after(done("validate", "failure"))),
			want: `"validate" failed`, failed: true},
		"one check runs": {ci: ci("pending", "ci_check_pending", "in_progress", running("validate")), want: `"validate" is still running`},
		"two checks run": {ci: ci("unproven", "ci_required_check_missing", "in_progress", running("build"), running("race")), want: `"build" and "race" are still running`},
		"one runs, one waits": {ci: ci("unproven", "ci_required_check_missing", "in_progress", running("build"), queued(mac)),
			want: `"Native smoke (macos-latest)" and "build" have not finished yet`},
		"many checks run": {ci: ci("unproven", "ci_required_check_missing", "in_progress", running("a"), running("b"), queued("c")),
			want: `CI is still running; not passed yet: "validate"`},
		"never reported": {ci: ci("unproven", "ci_required_check_missing", "completed", done("build", "success")),
			want: `no result on this version yet from "validate"`},
		"result can't be confirmed": {ci: ci("unproven", "ci_check_ambiguous", "completed"),
			want: `FireController could not confirm the result of "validate" on GitHub`},
		"an older run was rerun": {ci: ci("unproven", "ci_later_rerun_unproven", "completed"),
			want: "an older CI run was rerun and has not passed; if it is stuck, cancel it, then start a new run"},
		"results moved": {ci: func(o *reviewprovider.CIObservation) { o.State, o.Reason = "unproven", "ci_observation_changed" }, want: ciMoved},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGateFixture()
			f.changeCI = tc.ci
			f.reconcile(t, &Reconciler{})
			got := githubStatusPayload(f.repo.FullName, f.statuses[f.pulls[0].MergeHint])
			state := "pending"
			if tc.failed {
				state = "failure"
			}
			if want := "Reviews closed. Held: PR #1 — " + tc.want + "."; got.State != state || got.Description != want {
				t.Fatalf("got %s %q\nwant %s %q", got.State, got.Description, state, want)
			}
		})
	}
	t.Run("CI can't be read", func(t *testing.T) {
		f := newGateFixture()
		f.ciErr = errors.New("private read diagnostic")
		f.reconcile(t, &Reconciler{})
		if got := githubStatusPayload(f.repo.FullName, f.statuses[f.pulls[0].MergeHint]).Description; got != "Reviews closed. Held: PR #1 — "+ciUnread+"." {
			t.Fatal(got)
		}
	})
}

func TestMergeGateSaysWhyGitHubsTestMergeIsMissing(t *testing.T) {
	for want, candidate := range map[string]reviewprovider.CICandidate{
		"it has merge conflicts with main":                                {MergeState: "conflicting"},
		"GitHub is still working out whether it merges cleanly into main": {MergeState: "pending"},
		"GitHub has no usable test merge of it into main yet":             {MergeState: "unproven"},
	} {
		if got := mergeText(candidate, true, "main"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got := mergeText(reviewprovider.CICandidate{MergeState: "conflicting"}, false, "main"); strings.Contains(got, "conflicts") {
		t.Errorf("a read of another version explained this one: %q", got)
	}
}

func TestQuotedShortensNames(t *testing.T) {
	if got := quoted([]string{"c", "a", "", "b", "a", "d"}); got != `"a", "b" and others` {
		t.Error(got)
	}
	if got := quoted([]string{strings.Repeat("界", 60)}); len([]rune(got)) != 50 || !strings.HasSuffix(got, `…"`) {
		t.Error(got)
	}
}
