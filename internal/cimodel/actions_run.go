package cimodel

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

// ValidRunState checks the status and conclusion together for a run or job.
func ValidRunState(status, conclusion string) bool {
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

// RunPriority orders jobs for display before the job ID breaks ties.
func RunPriority(status, conclusion string) int {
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
