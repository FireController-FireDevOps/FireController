package client

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type ActionsRunDiagnosticOptions struct {
	RunID      int64 `json:"run_id"`
	RunAttempt int64 `json:"run_attempt"`
	Limit      int   `json:"limit,omitempty"`
	// WaitSeconds waits up to 900 seconds for the run to end; zero reads now.
	WaitSeconds int `json:"wait_seconds,omitempty"`
}
type ActionsRunDiagnosticRun = cimodel.ActionsRunDiagnosticRun
type ActionsRunDiagnosticJob = cimodel.ActionsRunDiagnosticJob
type ActionsRunDiagnostic = cimodel.ActionsRunDiagnostic

// ActionsRunBudget is the transport budget of a run read with this wait.
func ActionsRunBudget(waitSeconds int) time.Duration {
	if waitSeconds <= 0 {
		return ActionsDiagnosticBudget
	}
	// actionsRunDiagnosticHTTP starts the wait after setup. Keep the full
	// diagnostic budget for the final read and response after that wait.
	const setup = 20 * time.Second
	return setup + time.Duration(waitSeconds)*time.Second + ActionsDiagnosticBudget
}

func ValidateActionsRunDiagnosticOptions(o ActionsRunDiagnosticOptions) error {
	if o.RunID <= 0 || o.RunAttempt <= 0 || o.Limit < 0 || o.Limit > 20 {
		return fail("validation_failed", "The Actions run diagnostic requires a positive run ID and attempt, and a bounded job limit.", "Use positive run and attempt IDs and a limit from 1 to 20, or use 0 for the default of 10.", http.StatusBadRequest)
	}
	if ValidateReviewOperationWait(o.WaitSeconds) != nil {
		return fail("validation_failed", "wait_seconds must be from 0 to 900.", "Use a wait from 0 to 900 seconds. No request was sent.", http.StatusBadRequest)
	}
	return nil
}
func (c *Client) ActionsRun(ctx context.Context, o ActionsRunDiagnosticOptions) (ActionsRunDiagnostic, error) {
	if err := ValidateActionsRunDiagnosticOptions(o); err != nil {
		return ActionsRunDiagnostic{}, err
	}
	if o.Limit == 0 {
		o.Limit = 10
	}
	body, err := json.Marshal(o)
	if err != nil {
		return ActionsRunDiagnostic{}, validation()
	}
	var out ActionsRunDiagnostic
	err = c.requestWithTimeout(ctx, http.MethodPost, c.projectPath("reviews", "actions-run", "observe"), nil, true, "", body, http.StatusOK, false, &out, 8<<10, decodeReviewResponse, nil, ActionsRunBudget(o.WaitSeconds))
	if err != nil {
		return ActionsRunDiagnostic{}, actionsDiagnosticFailure(err)
	}
	if !validActionsRunDiagnostic(out, c.identity.ProjectID, o) {
		return ActionsRunDiagnostic{}, invalidResponse()
	}
	return out, nil
}
func actionsRunOptionalTime(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, value)
}
func validActionsRunDiagnostic(out ActionsRunDiagnostic, project string, o ActionsRunDiagnosticOptions) bool {
	observed, err := time.Parse(time.RFC3339Nano, out.ObservedAt)
	if out.ProjectID != project || out.RepositoryID <= 0 || !repositoryPattern.MatchString(out.Repository) || err != nil || observed.IsZero() || out.Limit != o.Limit || out.Total < 0 || out.Total > 800 || out.Pending < 0 || out.Running < 0 || out.Completed < 0 || out.Pending > out.Total || out.Running > out.Total || out.Completed > out.Total || out.Pending+out.Running+out.Completed != out.Total || out.Jobs == nil || len(out.Jobs) > o.Limit || out.Omitted != out.Total-len(out.Jobs) || out.Omitted < 0 || out.Capacity != "unknown" || out.Completeness != "non_atomic_attempt_jobs" {
		return false
	}
	run := out.Run
	if out.TimedOut && (o.WaitSeconds == 0 || run.Status == "completed") {
		return false
	}
	created, a := time.Parse(time.RFC3339Nano, run.CreatedAt)
	updated, b := time.Parse(time.RFC3339Nano, run.UpdatedAt)
	if run.ID != o.RunID || run.RunAttempt != o.RunAttempt || run.CheckSuiteID <= 0 || run.WorkflowID <= 0 || run.RunNumber <= 0 || !controlHex(run.HeadSHA, 40) || !cimodel.ValidDiagnosticEvent(run.Event) || !cimodel.ValidRunState(run.Status, run.Conclusion) || a != nil || b != nil || created.IsZero() || updated.Before(created) || updated.After(observed.Add(5*time.Second)) {
		return false
	}
	ids, checks := map[int64]bool{}, map[int64]bool{}
	pending, running, completed := 0, 0, 0
	previousPriority, previousID := -1, int64(0)
	for _, job := range out.Jobs {
		start, a := actionsRunOptionalTime(job.StartedAt)
		end, b := actionsRunOptionalTime(job.CompletedAt)
		priority := cimodel.RunPriority(job.Status, job.Conclusion)
		if job.ID <= 0 || job.CheckRunID <= 0 || ids[job.ID] || checks[job.CheckRunID] || !reviewprovider.ValidActionsDiagnosticJobLabel(job.Name) || !cimodel.ValidRunState(job.Status, job.Conclusion) || a != nil || b != nil || job.Status == "in_progress" && (start.IsZero() || start.After(observed.Add(5*time.Second))) || (job.Status == "completed") != !end.IsZero() || !start.IsZero() && !end.IsZero() && end.Before(start) && !(job.Status == "completed" && (job.Conclusion == "skipped" || job.Conclusion == "cancelled")) || end.After(observed.Add(5*time.Second)) || priority < previousPriority || priority == previousPriority && job.ID <= previousID {
			return false
		}
		ids[job.ID], checks[job.CheckRunID] = true, true
		previousPriority, previousID = priority, job.ID
		switch job.Status {
		case "in_progress":
			running++
		case "completed":
			completed++
		default:
			pending++
		}
	}
	return pending <= out.Pending && running <= out.Running && completed <= out.Completed
}
