package cimodel

import "unicode/utf8"

type ActionsDiagnosticRun struct {
	ID           int64  `json:"id"`
	CheckSuiteID int64  `json:"check_suite_id"`
	WorkflowID   int64  `json:"workflow_id"`
	RunNumber    int64  `json:"run_number"`
	RunAttempt   int64  `json:"run_attempt"`
	HeadSHA      string `json:"head_sha"`
	Event        string `json:"event"`
	Status       string `json:"status"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

type ActionsDiagnostic struct {
	ProjectID    string                 `json:"project_id"`
	Repository   string                 `json:"repository"`
	RepositoryID int64                  `json:"repository_id"`
	ObservedAt   string                 `json:"observed_at"`
	AgeHours     int                    `json:"age_hours"`
	Limit        int                    `json:"limit"`
	Scanned      int                    `json:"scanned"`
	Aged         int                    `json:"aged"`
	Omitted      int                    `json:"omitted"`
	Capacity     string                 `json:"capacity"`
	Completeness string                 `json:"completeness"`
	Runs         []ActionsDiagnosticRun `json:"runs"`
}

// ValidDiagnosticEvent checks the event label shared by both Actions diagnostics.
func ValidDiagnosticEvent(value string) bool {
	if len(value) == 0 || len(value) > 64 || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x21 || r == 0x7f {
			return false
		}
	}
	return true
}
