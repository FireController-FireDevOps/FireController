package mergegate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// The gate's status is often all a person sees of a held PR, so each hold says
// in plain words what the PR waits for and names the check when it is known.
// The words never decide anything. They hold no counts or times: every new
// text is a new GitHub status, and GitHub limits those per commit.
const (
	reviewsUnread = "FireController could not read its own review records; it will try again"
	ciUnread      = "FireController could not read the CI results from GitHub; it will try again"
	ciMoved       = "something changed while FireController was checking the CI; it will check again"
	ciPassEnded   = "CI failed on this commit, so the coordinator's pass no longer counts"
)

func holdText(number int64, text string) string {
	return fmt.Sprintf("PR #%d — %s", number, text)
}

// mergeText says why GitHub's test merge of the PR can't be judged.
func mergeText(candidate reviewprovider.CICandidate, matches bool, base string) string {
	switch {
	case !matches:
		return "FireController could not read this PR's current state from GitHub; it will try again"
	case candidate.MergeState == "conflicting":
		return "it has merge conflicts with " + base
	case candidate.MergeState == "pending":
		return "GitHub is still working out whether it merges cleanly into " + base
	}
	return "GitHub has no usable test merge of it into " + base + " yet"
}

// ciFailedText names the failed required checks. A job GitHub found no machine
// for never ran, so its failure says nothing about the code.
func ciFailedText(proof reviewprovider.CIObservation) string {
	var failed, noMachine []string
	onlyMachines := true
	for _, check := range proof.Assessment.Checks {
		if check.State != "failed" {
			continue
		}
		failed = append(failed, check.Context)
		var missing []string
		if i := slices.IndexFunc(proof.Attempts, func(a reviewprovider.ActionsAttempt) bool {
			return check.RunID > 0 && a.RunID == check.RunID && a.State == "complete"
		}); i >= 0 {
			missing = proof.Attempts[i].JobsWithoutMachine()
		}
		onlyMachines = onlyMachines && len(missing) > 0
		noMachine = append(noMachine, missing...)
	}
	names := quoted(failed)
	switch {
	case names == "":
		return "a required CI check failed"
	case !onlyMachines:
		return names + " failed"
	case slices.ContainsFunc(failed, func(name string) bool { return !slices.Contains(noMachine, name) }):
		return "GitHub had no machine for " + quoted(noMachine) + ", so " + names + " failed; rerun CI"
	}
	return "GitHub had no machine for " + names + ", so it never ran; rerun CI"
}

// ciWaitingText says what running CI still waits for. One or two unfinished
// checks are named; with more, the required check that waits for them is.
func ciWaitingText(proof reviewprovider.CIObservation) string {
	open := unfinishedChecks(proof)
	names := make([]string, 0, len(open))
	queued, running := len(open) > 0, true
	for _, check := range open {
		names = append(names, check.Name)
		queued = queued && check.Status == "queued"
		running = running && check.Status == "in_progress"
	}
	names = distinct(names)
	verb := "has"
	if len(names) > 1 {
		verb = "have"
	}
	switch {
	case queued && len(names) <= 2:
		return "waiting for GitHub to find a machine for " + quoted(names)
	case queued:
		return "waiting for GitHub to find machines for its CI checks"
	case len(names) == 0 || len(names) > 2:
		if required := unsettledChecks(proof); required != "" {
			return "CI is still running; not passed yet: " + required
		}
		return "required CI checks are still running"
	case running && len(names) == 1:
		return quoted(names) + " is still running"
	case running:
		return quoted(names) + " are still running"
	}
	return quoted(names) + " " + verb + " not finished yet"
}

// ciUnsettledText says why CI that neither failed nor plainly runs can't pass.
func ciUnsettledText(proof reviewprovider.CIObservation) string {
	missing := slices.ContainsFunc(proof.Assessment.Checks, func(check reviewprovider.RequiredCIAssessmentCheck) bool {
		return check.Reason == "ci_required_check_missing" || check.Reason == "ci_current_check_missing"
	})
	required := unsettledChecks(proof)
	switch {
	case missing && len(unfinishedChecks(proof)) > 0:
		return ciWaitingText(proof)
	case missing && required != "":
		return "no result on this version yet from " + required
	case missing:
		return "a required CI check has no result on this version yet"
	case proof.Reason == "ci_observation_changed":
		return ciMoved
	case slices.ContainsFunc(proof.Assessment.Checks, func(check reviewprovider.RequiredCIAssessmentCheck) bool {
		return check.Reason == "ci_later_rerun_unproven"
	}):
		return "an older CI run was rerun and has not passed; if it is stuck, cancel it, then start a new run"
	case required != "":
		return "FireController could not confirm the result of " + required + " on GitHub"
	}
	return ciUnread
}

// unfinishedChecks lists the queued and running checks of the workflows that
// report the required checks, or of every PR workflow when that isn't known.
func unfinishedChecks(proof reviewprovider.CIObservation) []reviewprovider.CICheckRun {
	if proof.Results == nil || proof.Actions == nil {
		return nil
	}
	suites := map[int64]bool{}
	for _, run := range proof.Actions.Runs {
		if run.Event == "workflow_dispatch" || run.Event == "workflow_run" {
			continue
		}
		suites[run.CheckSuiteID] = len(proof.Attempts) == 0 || slices.ContainsFunc(proof.Attempts, func(a reviewprovider.ActionsAttempt) bool {
			return a.WorkflowID == run.WorkflowID
		})
	}
	var open []reviewprovider.CICheckRun
	for _, check := range proof.Results.Checks {
		if check.Status != "completed" && suites[check.SuiteID] {
			open = append(open, check)
		}
	}
	return open
}

// unsettledChecks names the required checks that have neither passed nor failed.
func unsettledChecks(proof reviewprovider.CIObservation) string {
	var names []string
	for _, check := range proof.Assessment.Checks {
		if check.State != "satisfied" && check.State != "failed" {
			names = append(names, check.Context)
		}
	}
	return quoted(names)
}

func distinct(names []string) []string {
	names = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == "" })
	slices.Sort(names)
	return slices.Compact(names)
}

// quoted joins check names for a status text, shortening long ones because
// GitHub shows only 140 characters.
func quoted(names []string) string {
	names = distinct(names)
	const limit = 48
	for i, name := range names {
		if runes := []rune(name); len(runes) > limit {
			name = strings.TrimSpace(string(runes[:limit-1])) + "…"
		}
		names[i] = `"` + name + `"`
	}
	if len(names) > 2 {
		names = append(names[:2:2], "others")
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
