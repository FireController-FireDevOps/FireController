package reviewprovider

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type CIMainJobSelector struct {
	WorkflowID int64  `json:"workflow_id"`
	Name       string `json:"name"`
}

func (s CIMainJobSelector) Valid() bool {
	return s.WorkflowID > 0 && len(s.Name) <= 255 && strings.TrimSpace(s.Name) != "" && validPlainText(s.Name, 255)
}

type CIMainJobObservation struct {
	CIMainJobSelector
	RunID         int64  `json:"run_id"`
	RunAttempt    int64  `json:"run_attempt"`
	RunURL        string `json:"run_url"`
	JobID         int64  `json:"job_id,omitempty"`
	Status        string `json:"status"`
	PRAttribution string `json:"pr_attribution,omitempty"`
}

// Filter eligibility before ranking, while the shared selector validates every row.
func latestMainJobRuns(in ActionsHeadInventory, headOnly bool, pullNumber int64, selectors []CIMainJobSelector) (ActionsHeadInventory, error) {
	eligible := func(run ActionsHeadRun) bool {
		number := run.mainJobPull
		if number == 0 {
			number = run.namedPull.number
		}
		return number == 0 || number == pullNumber || number == mainJobPullUnknown
	}
	events := []string{"pull_request"}
	if !headOnly {
		events = append(events, "push")
	}
	latest, err := latestActionsRunsMatching(in, eligible, events...)
	if err != nil {
		return latest, err
	}
	for _, run := range latest.Runs {
		// Do not fall back to an older row when a newer eligible row's PR
		// association could not be interpreted.
		if run.mainJobPull == mainJobPullUnknown && slices.ContainsFunc(selectors, func(selector CIMainJobSelector) bool {
			return selector.WorkflowID == run.WorkflowID
		}) {
			return ActionsHeadInventory{}, invalidResponse(false, http.StatusOK)
		}
	}
	return latest, nil
}

// ObserveCIGateWithMainJobs shares the ordinary gate and attention budget.
// Main jobs are informational only and cannot supply required status credit.
func (g *GitHub) ObserveCIGateWithMainJobs(ctx context.Context, target CITarget, gate string, workflows, heads, historical []int64, selectors []CIMainJobSelector) (CIObservation, []CIWorkflowFailure, error) {
	if ctx == nil || len(selectors) > 16 {
		return CIObservation{}, nil, invalidSelector()
	}
	seen := map[CIMainJobSelector]bool{}
	ids := map[int64]bool{}
	for _, id := range workflows {
		ids[id] = true
	}
	for _, selector := range selectors {
		if !selector.Valid() || seen[selector] {
			return CIObservation{}, nil, invalidSelector()
		}
		seen[selector], ids[selector.WorkflowID] = true, true
	}
	if len(ids) > 16 {
		return CIObservation{}, nil, invalidSelector()
	}
	ctx, cancel := context.WithTimeout(ctx, CIObservationTimeout)
	defer cancel()
	// Explicit failure attention gets the shared budget first, including its
	// bounded skipped-run walk and inventory recheck. Named progress is
	// informational; it cannot suppress evidence already proven there.
	o, failures, err := g.observeCIGateWithWorkflowAttention(ctx, target, gate, workflows, heads, historical)
	if err != nil || !canCollectCIMainJobs(o, target, selectors) {
		return o, failures, err
	}
	attempts := append(append([]ActionsAttempt(nil), o.Attempts...), o.WorkflowAttempts...)
	rows, inventories, _, err := g.collectCurrentCIMainJobs(ctx, o, target, selectors, attempts)
	if err != nil {
		return o, failures, err
	}
	if len(rows) == 0 {
		return o, failures, nil
	}
	bound := make(map[[3]int64]bool)
	for i, inventory := range inventories {
		current, readErr := g.ActionsRunsForHead(ctx, inventory.Repository, inventory.RepositoryID, inventory.HeadSHA)
		if readErr != nil {
			return o, failures, &CIWorkflowAttentionError{Cause: readErr}
		}
		if !sameCIActions(inventory, current) {
			return o, failures, nil
		}
		headOnly := len(inventories) == 2 && i == 0
		before, beforeErr := latestMainJobRuns(inventory, headOnly, target.PullNumber, selectors)
		after, afterErr := latestMainJobRuns(current, headOnly, target.PullNumber, selectors)
		if beforeErr != nil || afterErr != nil || !sameCIActions(before, after) {
			return o, failures, nil
		}
		recordMainJobPRAttribution(bound, before, after, target)
	}
	final, readErr := g.pullCICandidate(ctx, target.Repository, target.RepositoryID, target.PullNumber, target.HeadSHA, make(map[string]githubCIMerge, 2))
	if readErr != nil {
		return o, failures, &CIWorkflowAttentionError{Cause: readErr}
	}
	final, readErr = g.provenPreviousBase(ctx, final)
	if readErr != nil {
		return o, failures, &CIWorkflowAttentionError{Cause: readErr}
	}
	if sameCICandidate(*o.Candidate, final) && mainJobCandidateAllowed(o, final, target) {
		exactComparison := matchesCITarget(final, target)
		for i := range rows {
			row := &rows[i]
			row.PRAttribution = "unproven"
			if exactComparison && bound[[3]int64{row.WorkflowID, row.RunID, row.RunAttempt}] {
				row.PRAttribution = "exact_pr_comparison"
			}
		}
		o.MainJobs = rows
	}
	return o, failures, nil
}

// Compare the original associations explicitly: sameCIActions intentionally
// ignores them. A positive is informational and does not identify the tested merge.
func recordMainJobPRAttribution(bound map[[3]int64]bool, before, after ActionsHeadInventory, target CITarget) {
	matching := make(map[[3]int64]bool)
	for _, run := range before.Runs {
		if run.Event == "pull_request" && run.attributesNamedPull(target) {
			matching[[3]int64{run.WorkflowID, run.ID, run.RunAttempt}] = true
		}
	}
	for _, run := range after.Runs {
		key := [3]int64{run.WorkflowID, run.ID, run.RunAttempt}
		if matching[key] && run.Event == "pull_request" && run.attributesNamedPull(target) {
			bound[key] = true
		}
	}
}

// The non-strict exception is head-only and informational. In particular it
// cannot pass a stale merge inventory to the existing exact-job collector.
func mainJobCandidateAllowed(o CIObservation, candidate CICandidate, target CITarget) bool {
	return matchesCITarget(candidate, target) ||
		o.Selection == "head" && o.SelectedCommitSHA == target.HeadSHA && o.Actions != nil && o.Actions.HeadSHA == target.HeadSHA &&
			o.Actions.RepositoryID == target.RepositoryID && strings.EqualFold(o.Actions.Repository, target.Repository) &&
			NonstrictHeadCICandidate(candidate, target, o.Authority)
}

func canCollectCIMainJobs(o CIObservation, target CITarget, selectors []CIMainJobSelector) bool {
	if len(selectors) == 0 || o.Candidate == nil || o.Actions == nil || !mainJobCandidateAllowed(o, *o.Candidate, target) ||
		o.State != o.Assessment.State || o.Reason != o.Assessment.Reason || o.State == "satisfied" || o.State == "failed" || o.State == "not_required" {
		return false
	}
	for _, check := range o.Assessment.Checks {
		if check.State == "failed" {
			return false
		}
	}
	return true
}

func (g *GitHub) collectCurrentCIMainJobs(ctx context.Context, o CIObservation, target CITarget, selectors []CIMainJobSelector, attempts []ActionsAttempt) ([]CIMainJobObservation, []ActionsHeadInventory, []ActionsAttempt, error) {
	var rows []CIMainJobObservation
	headWorkflows := map[int64]bool{}
	inventories := []ActionsHeadInventory{*o.Actions}
	if o.Actions.HeadSHA != target.HeadSHA {
		head, readErr := g.ActionsRunsForHead(ctx, target.Repository, target.RepositoryID, target.HeadSHA)
		if readErr != nil {
			return rows, inventories, attempts, &CIWorkflowAttentionError{Cause: readErr}
		}
		inventories = append([]ActionsHeadInventory{head}, inventories...)
	}
	for i, inventory := range inventories {
		headOnly := len(inventories) == 2 && i == 0
		latest, err := latestMainJobRuns(inventory, headOnly, target.PullNumber, selectors)
		if err != nil {
			return rows, inventories, attempts, &CIWorkflowAttentionError{Cause: err}
		}
		for _, run := range latest.Runs {
			selected := false
			for _, selector := range selectors {
				selected = selected || selector.WorkflowID == run.WorkflowID
			}
			if (!headOnly && headWorkflows[run.WorkflowID]) || !selected {
				continue
			}
			if headOnly {
				headWorkflows[run.WorkflowID] = true
			}
			var attempt ActionsAttempt
			matches := 0
			for _, old := range attempts {
				if matchingCIWorkflowAttempt(run, old) {
					attempt, matches = old, matches+1
				}
			}
			if matches > 1 {
				continue
			}
			if matches == 0 && len(attempts) < 32 {
				attempt, err = g.CurrentActionsAttempt(ctx, inventory.Repository, inventory.HeadSHA, run.CheckSuiteID)
				if err != nil {
					return rows, inventories, attempts, &CIWorkflowAttentionError{Cause: err}
				}
				attempts = append(attempts, attempt)
			}
			for _, selector := range selectors {
				if selector.WorkflowID == run.WorkflowID {
					rows = append(rows, projectCIMainJob(run, attempt, selector))
				}
			}
		}
	}
	return rows, inventories, attempts, nil
}

func projectCIMainJob(run ActionsHeadRun, attempt ActionsAttempt, selector CIMainJobSelector) CIMainJobObservation {
	out := CIMainJobObservation{CIMainJobSelector: selector, RunID: run.ID, RunAttempt: run.RunAttempt,
		RunURL: "https://github.com/" + run.Repository + "/actions/runs/" + strconv.FormatInt(run.ID, 10), Status: "not_observed"}
	if run.Status == "queued" || run.Status == "requested" {
		out.Status = "queued"
	}
	if !validCIWorkflowJobs(run, attempt) {
		return out
	}
	var exact ActionsJob
	for _, job := range attempt.Jobs {
		if job.Name != selector.Name {
			continue
		}
		if exact.ID != 0 {
			return out
		}
		exact = job
	}
	switch exact.Status {
	case "queued":
		out.Status = "waiting_for_runner"
	case "in_progress":
		out.Status = "running"
	case "completed":
		out.Status = "completed"
	default:
		return out
	}
	out.JobID = exact.ID
	return out
}
