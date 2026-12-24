package client

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type ActionsRunDiagnosticOptions struct {
	RunID      int64 `json:"run_id"`
	RunAttempt int64 `json:"run_attempt"`
	Limit      int   `json:"limit,omitempty"`
	// WaitSeconds waits up to 900 seconds for the run to end; zero reads now.
	WaitSeconds int `json:"wait_seconds,omitempty"`
}
type ActionsRunDiagnosticRun struct {
	ID           int64  `json:"id"`
	CheckSuiteID int64  `json:"check_suite_id"`
	WorkflowID   int64  `json:"workflow_id"`
	RunNumber    int64  `json:"run_number"`
	RunAttempt   int64  `json:"run_attempt"`
	HeadSHA      string `json:"head_sha"`
	Event        string `json:"event"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}
type ActionsRunDiagnosticJob struct {
	ID          int64  `json:"id"`
	CheckRunID  int64  `json:"check_run_id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
}
type ActionsRunDiagnostic struct {
	ProjectID    string                    `json:"project_id"`
	Repository   string                    `json:"repository"`
	RepositoryID int64                     `json:"repository_id"`
	ObservedAt   string                    `json:"observed_at"`
	Run          ActionsRunDiagnosticRun   `json:"run"`
	Limit        int                       `json:"limit"`
	Total        int                       `json:"total"`
	Pending      int                       `json:"pending"`
	Running      int                       `json:"running"`
	Completed    int                       `json:"completed"`
	Omitted      int                       `json:"omitted"`
	Capacity     string                    `json:"capacity"`
	Completeness string                    `json:"completeness"`
	Jobs         []ActionsRunDiagnosticJob `json:"jobs"`
	// TimedOut marks a requested wait that ended before the run did.
	TimedOut bool `json:"timed_out,omitempty"`
}

// ActionsRunBudget is the transport budget of a run read with this wait.
func ActionsRunBudget(waitSeconds int) time.Duration {
	return ActionsDiagnosticBudget + time.Duration(max(waitSeconds, 0))*time.Second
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
func actionsRunState(status, conclusion string) bool {
	if status == "completed" {
		switch conclusion {
		case "success", "failure", "neutral", "cancelled", "skipped", "timed_out", "action_required", "stale", "startup_failure":
			return true
		}
		return false
	}
	switch status {
	case "queued", "in_progress", "waiting", "pending", "requested":
		return conclusion == ""
	}
	return false
}
func actionsRunPriority(status, conclusion string) int {
	if status == "in_progress" {
		return 0
	}
	if status == "completed" {
		switch conclusion {
		case "success", "skipped", "neutral":
			return 3
		default:
			return 2
		}
	}
	return 1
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
	if run.ID != o.RunID || run.RunAttempt != o.RunAttempt || run.CheckSuiteID <= 0 || run.WorkflowID <= 0 || run.RunNumber <= 0 || !controlHex(run.HeadSHA, 40) || !actionsDiagnosticEvent(run.Event) || !actionsRunState(run.Status, run.Conclusion) || a != nil || b != nil || created.IsZero() || updated.Before(created) || updated.After(observed.Add(5*time.Second)) {
		return false
	}
	ids, checks := map[int64]bool{}, map[int64]bool{}
	pending, running, completed := 0, 0, 0
	previousPriority, previousID := -1, int64(0)
	for _, job := range out.Jobs {
		start, a := actionsRunOptionalTime(job.StartedAt)
		end, b := actionsRunOptionalTime(job.CompletedAt)
		priority := actionsRunPriority(job.Status, job.Conclusion)
		if job.ID <= 0 || job.CheckRunID <= 0 || ids[job.ID] || checks[job.CheckRunID] || !reviewprovider.ValidActionsDiagnosticJobLabel(job.Name) || !actionsRunState(job.Status, job.Conclusion) || a != nil || b != nil || job.Status == "in_progress" && start.IsZero() || (job.Status == "completed") != !end.IsZero() || !start.IsZero() && !end.IsZero() && end.Before(start) && !(job.Status == "completed" && (job.Conclusion == "skipped" || job.Conclusion == "cancelled")) || end.After(observed.Add(5*time.Second)) || priority < previousPriority || priority == previousPriority && job.ID <= previousID {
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
