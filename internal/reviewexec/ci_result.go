package reviewexec

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// actionsAppID is the GitHub App that posts every GitHub Actions check and
// every commit status written with a workflow's own token.
const actionsAppID = 15368

// headCIResult is the finished CI result of one PR head, for messages only. It
// never feeds the merge gate, the stored CI state or merge permission.
type headCIResult struct {
	State string // success, failure, or empty while CI is not settled
	// Unchanged: every failure is a new run of a workflow that had already
	// passed on this head, so the code did not change in between (a title or
	// description edit, a label or a reopen). The caller also compares the base.
	Unchanged bool
}

// settledHeadCI reads the result from one validated observation. The review
// gate is FireController's own verdict on reviews, not CI, so it never counts.
// With an integration branch, required checks can also wait on that branch, and
// stacked PRs run other checks than the default branch requires, so the head's
// own workflow runs decide, exactly as they do for integration.
func settledHeadCI(o reviewprovider.CIObservation, integration bool) headCIResult {
	if o.Actions == nil {
		return headCIResult{}
	}
	if integration {
		if o.Actions.HeadSHA != o.Target.HeadSHA {
			return headCIResult{}
		}
		latest := latestHeadRuns(o.Actions.Runs)
		if slices.ContainsFunc(latest, headRunUnfinished) {
			return headCIResult{}
		}
		switch IntegrationHeadCI(o.Actions.Runs) {
		case "green":
			return headCIResult{State: "success"}
		case "failed":
			var failed []int64
			for _, run := range latest {
				if !headRunPassed(run) {
					failed = append(failed, run.ID)
				}
			}
			return headCIResult{State: "failure", Unchanged: rerunsWithoutChange(o.Actions.Runs, failed)}
		}
		return headCIResult{}
	}
	if o.Authority.State != "complete" {
		return headCIResult{}
	}
	var failed []int64
	required, satisfied, gated := 0, 0, false
	for _, check := range o.Assessment.Checks {
		if strings.EqualFold(check.Context, reviewprovider.MergeGateContext) {
			gated = true
			continue
		}
		required++
		switch check.State {
		case "pending":
			return headCIResult{}
		case "satisfied":
			satisfied++
		case "failed":
			failed = append(failed, check.RunID)
		}
	}
	switch {
	case len(failed) > 0:
		// An observation that was itself downgraded proves no failure.
		if o.State != "failed" && !ciWatchRequiredFailure(o) {
			return headCIResult{}
		}
		return headCIResult{State: "failure", Unchanged: rerunsWithoutChange(o.Actions.Runs, failed)}
	case required > 0 && satisfied == required && (o.State == "satisfied" || gated && o.Assessment.State == o.State):
		return headCIResult{State: "success"}
	}
	return headCIResult{}
}

// rerunGrace is how long a run that only lacked a machine has to be rerun, by a
// person or a workflow, before its message goes out.
const rerunGrace = 10 * time.Minute

type actionsRunReader interface {
	ActionsRunAttempt(context.Context, reviewprovider.ActionsHeadRun) (reviewprovider.ActionsAttempt, error)
}

// jobsWithoutMachine names the jobs GitHub never gave a machine when they are
// the only reason a settled head failed, so nothing in it was tested and found
// wrong. wait asks the caller to hold the message: the run is being rerun or
// still may be. Any other failed job, and any doubt, is an ordinary failure.
// A Mac job without a machine was announced as "CI failed" on #45 half a
// minute before its rerun (23 Dec 2026).
func jobsWithoutMachine(ctx context.Context, reader any, o reviewprovider.CIObservation, integration bool, now time.Time) (names []string, wait bool) {
	attempts, ok := reader.(actionsRunReader)
	if !ok || o.Actions == nil {
		return nil, false
	}
	var failed []reviewprovider.ActionsHeadRun
	if integration {
		for _, run := range latestHeadRuns(o.Actions.Runs) {
			if !headRunPassed(run) {
				failed = append(failed, run)
			}
		}
	} else {
		for _, check := range o.Assessment.Checks {
			if check.State != "failed" || strings.EqualFold(check.Context, reviewprovider.MergeGateContext) {
				continue
			}
			i := slices.IndexFunc(o.Actions.Runs, func(run reviewprovider.ActionsHeadRun) bool { return check.RunID > 0 && run.ID == check.RunID })
			if i < 0 {
				return nil, false
			}
			if !slices.ContainsFunc(failed, func(run reviewprovider.ActionsHeadRun) bool { return run.ID == check.RunID }) {
				failed = append(failed, o.Actions.Runs[i])
			}
		}
	}
	// A run canceled as a whole ends "cancelled" and says nothing about machines.
	if len(failed) == 0 || slices.ContainsFunc(failed, func(run reviewprovider.ActionsHeadRun) bool {
		return run.Status != "completed" || run.Conclusion != "failure"
	}) {
		return nil, false
	}
	for _, run := range failed {
		attempt, err := attempts.ActionsRunAttempt(ctx, run)
		if err != nil {
			return nil, false
		}
		if attempt.State != "complete" || attempt.RunAttempt != run.RunAttempt || attempt.Status != "completed" {
			return nil, true // it moved since the inventory: a rerun started
		}
		missing := 0
		for _, job := range attempt.Jobs {
			switch {
			case job.NoRunner:
				names = append(names, job.Name)
				missing++
			case job.Conclusion != "success" && job.Conclusion != "skipped" && job.Conclusion != "neutral":
				return nil, false
			}
		}
		if missing == 0 {
			return nil, false
		}
		wait = wait || now.Sub(run.UpdatedAt) < rerunGrace
	}
	slices.Sort(names)
	return slices.Compact(names), wait
}

// rerunsWithoutChange reports whether each failed run is a first attempt that
// started after an earlier run of the same workflow and event passed. The
// inventory holds one commit, so both ran on the same head. A manual rerun
// (a later attempt) or a failure without a run proves nothing.
func rerunsWithoutChange(runs []reviewprovider.ActionsHeadRun, failed []int64) bool {
	for _, id := range failed {
		i := slices.IndexFunc(runs, func(run reviewprovider.ActionsHeadRun) bool { return id > 0 && run.ID == id })
		if i < 0 || runs[i].RunAttempt != 1 {
			return false
		}
		if !slices.ContainsFunc(runs, func(run reviewprovider.ActionsHeadRun) bool {
			return run.WorkflowID == runs[i].WorkflowID && run.Event == runs[i].Event && run.CreatedAt.Before(runs[i].CreatedAt) &&
				run.Status == "completed" && run.Conclusion == "success"
		}) {
			return false
		}
	}
	return len(failed) > 0
}

// requiredFailuresWithoutChange applies rerunsWithoutChange to every failed
// required check, for the label on a CI wait. A failed review gate or a report
// has no run, so the label stays off. The caller also compares the base.
func requiredFailuresWithoutChange(o reviewprovider.CIObservation) bool {
	if o.Actions == nil {
		return false
	}
	var failed []int64
	for _, check := range o.Assessment.Checks {
		if check.State == "failed" {
			failed = append(failed, check.RunID)
		}
	}
	return rerunsWithoutChange(o.Actions.Runs, failed)
}

// latestHeadRuns keeps the newest run of every workflow and event.
func latestHeadRuns(runs []reviewprovider.ActionsHeadRun) []reviewprovider.ActionsHeadRun {
	type key struct {
		workflow int64
		event    string
	}
	at := map[key]int{}
	var latest []reviewprovider.ActionsHeadRun
	for _, run := range runs {
		k := key{run.WorkflowID, run.Event}
		i, seen := at[k]
		switch {
		case !seen:
			at[k] = len(latest)
			latest = append(latest, run)
		case run.CreatedAt.After(latest[i].CreatedAt) || run.CreatedAt.Equal(latest[i].CreatedAt) && run.ID > latest[i].ID:
			latest[i] = run
		}
	}
	return latest
}

func headRunUnfinished(run reviewprovider.ActionsHeadRun) bool { return run.Status != "completed" }

func headRunPassed(run reviewprovider.ActionsHeadRun) bool {
	return run.Status == "completed" && (run.Conclusion == "success" || run.Conclusion == "skipped" || run.Conclusion == "neutral")
}

// onlyReportsFailed: the only failed required checks are commit statuses that
// GitHub Actions posted, with no check run of their own. Such a report (for
// example "Develop contains head") says nothing about the head's own CI.
func onlyReportsFailed(o reviewprovider.CIObservation) bool {
	failed := false
	for _, check := range o.Assessment.Checks {
		if check.State != "failed" {
			continue
		}
		if check.CheckRunID != 0 || check.StatusID == 0 || check.AppID != actionsAppID {
			return false
		}
		failed = true
	}
	return failed
}

// ciWatchHoldsEarlyReport keeps a CI wait open when only a report has failed
// and the head's own runs are still going: the report is not the CI result.
func ciWatchHoldsEarlyReport(o reviewprovider.CIObservation) bool {
	return o.Actions != nil && onlyReportsFailed(o) && slices.ContainsFunc(latestHeadRuns(o.Actions.Runs), headRunUnfinished)
}
