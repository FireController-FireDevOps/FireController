package client

import (
	"context"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// JobChange is one What changed entry, written with a job's shareable summary.
type JobChange struct {
	JobID                   string `json:"job_id"`
	Title                   string `json:"title"`
	Body                    string `json:"body"`
	At                      string `json:"at"`
	AtIsLatestPossibleStart bool   `json:"at_is_latest_possible_start,omitempty"`
}

type JobChanges struct {
	ProjectID string      `json:"project_id"`
	Days      int         `json:"days"`
	Items     []JobChange `json:"items"`
	Truncated bool        `json:"truncated,omitempty"`
}

// JobChanges lists the What changed page, newest first. Zero days uses the
// page's own default.
func (c *Client) JobChanges(ctx context.Context, days int) (JobChanges, error) {
	if days < 0 || days > 30 {
		return JobChanges{}, validation()
	}
	query := url.Values{}
	if days != 0 {
		query.Set("days", strconv.Itoa(days))
	}
	var out JobChanges
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("changes"), query, true, "", nil, http.StatusOK, false, &out, 5<<20, decodeReviewResponse); err != nil {
		return JobChanges{}, err
	}
	if out.ProjectID != c.identity.ProjectID || out.Days < 1 || out.Days > 30 || (days == 0 && out.Days != 14) || days != 0 && out.Days != days || out.Items == nil || len(out.Items) > 300 || out.Truncated && len(out.Items) != 300 {
		return JobChanges{}, invalidResponse()
	}
	var previous time.Time
	for _, item := range out.Items {
		at, err := time.Parse(time.RFC3339Nano, item.At)
		if !validID(item.JobID) || !validTimestamp(item.At) || err != nil || !previous.IsZero() && at.After(previous) || item.Title == "" || !validSummaryText(item.Title, item.Body) {
			return JobChanges{}, invalidResponse()
		}
		previous = at
	}
	return out, nil
}

type BackupHealthRow struct {
	Label          string `json:"label,omitempty"`
	State          string `json:"state"`
	LastSuccessAt  string `json:"last_success_at,omitempty"`
	LastAttemptAt  string `json:"last_attempt_at,omitempty"`
	LastTransferAt string `json:"last_transfer_at,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// BackupHealth is the retained state of the local backup, each offsite copy and
// the last restore test. The read starts no backup.
type BackupHealth struct {
	Version   int               `json:"version"`
	CheckedAt string            `json:"checked_at"`
	Local     BackupHealthRow   `json:"local"`
	Offsite   []BackupHealthRow `json:"offsite"`
	Restore   *BackupHealthRow  `json:"restore,omitempty"`
}

func (c *Client) BackupHealth(ctx context.Context) (BackupHealth, error) {
	var out BackupHealth
	if err := c.get(ctx, c.projectPath("health", "backups"), nil, true, &out); err != nil {
		return BackupHealth{}, err
	}
	if out.Version != 1 || !validTimestamp(out.CheckedAt) || !validBackupHealthRow(out.Local) || out.Offsite == nil {
		return BackupHealth{}, invalidResponse()
	}
	for _, row := range out.Offsite {
		if !validBackupHealthRow(row) {
			return BackupHealth{}, invalidResponse()
		}
	}
	if out.Restore != nil && !validBackupHealthRow(*out.Restore) {
		return BackupHealth{}, invalidResponse()
	}
	return out, nil
}

// Missing timestamps denote unavailable retained evidence, not malformed rows.
func validBackupHealthRow(row BackupHealthRow) bool {
	if row.State == "" {
		return false
	}
	for _, at := range []string{row.LastSuccessAt, row.LastAttemptAt, row.LastTransferAt} {
		if at != "" && !validTimestamp(at) {
			return false
		}
	}
	return true
}

// Computers lists the computers this project's agents run on, with each one's
// latest reading and what FireController recently saw and did about it.
func (c *Client) Computers(ctx context.Context) (computers.List, error) {
	var out computers.List
	if err := c.get(ctx, c.projectPath("health", "computers"), nil, true, &out); err != nil {
		return computers.List{}, err
	}
	if out.ProjectID != c.identity.ProjectID || out.Items == nil {
		return computers.List{}, invalidResponse()
	}
	for _, item := range out.Items {
		if item.Host == "" || item.State == "" || !validTimestamp(item.SeenAt) || !validTimestamp(item.Since) || !item.Reading.Valid() || item.Events == nil {
			return computers.List{}, invalidResponse()
		}
	}
	return out, nil
}

// StuckWork is one of this project's own waits that needs someone: a blocked
// PR nobody has moved, a PR with no review owner, a quiet job, a missing worker
// startup or a stalled review.
type StuckWork struct {
	ProjectID       string   `json:"project_id"`
	ProjectName     string   `json:"project_name"`
	PullNumber      int64    `json:"pull_number,omitempty"`
	JobID           string   `json:"job_id,omitempty"`
	Kind            string   `json:"kind,omitempty"`
	Detail          string   `json:"detail"`
	Since           string   `json:"since"`
	Reminders       int      `json:"reminders"`
	Unowned         bool     `json:"unowned,omitempty"`
	Channel         string   `json:"channel,omitempty"`
	OperationID     string   `json:"operation_id,omitempty"`
	IssueID         string   `json:"issue_id,omitempty"`
	RelatedIssueIDs []string `json:"related_issue_ids,omitempty"`
}

type StuckWorkList struct {
	MayBeIncomplete bool        `json:"may_be_incomplete,omitempty"`
	ProjectID       string      `json:"project_id"`
	Items           []StuckWork `json:"items"`
}

// StuckWork lists the project's stuck work, which the website shows as a banner.
// The current service requires instance visibility. Only return this project.
func (c *Client) StuckWork(ctx context.Context) (StuckWorkList, error) {
	var result HealthIssueList
	if err := c.get(ctx, c.projectPath("health", "issues"), url.Values{"stuck_work": {"true"}}, true, &result); err != nil {
		return StuckWorkList{}, err
	}
	if !result.Visible {
		return StuckWorkList{}, fail("forbidden", "The issue list is not visible.", "Check the project and your health access.", 403)
	}
	// A local profile may store the handle. Resolve it once for this list
	// through the selected project, never from a row in the response.
	projectID := c.identity.ProjectID
	if c.credentialFile != "" && handlePattern.MatchString(projectID) {
		var project ProjectSummary
		if err := c.requestBounded(ctx, http.MethodGet, c.projectPath(), nil, true, "", nil, http.StatusOK, false, &project, 8<<10, decodeResponse); err != nil {
			return StuckWorkList{}, err
		}
		if !validID(project.ID) || (project.ID != projectID && project.Handle != projectID) {
			return StuckWorkList{}, invalidResponse()
		}
		projectID = project.ID
	}
	// readStuckReviewOperations limits the instance-wide result before
	// project filtering. A full page can hide even the first match.
	out := StuckWorkList{ProjectID: projectID, Items: []StuckWork{}, MayBeIncomplete: len(result.StuckWork) >= 50}
	for _, item := range result.StuckWork {
		if item.ProjectID != "" && item.ProjectID != projectID {
			continue
		}
		if item.ProjectID != projectID || item.Reminders < 0 || item.Detail == "" || !validTimestamp(item.Since) || item.PullNumber != 0 && !validPullNumber(item.PullNumber) {
			return StuckWorkList{}, invalidResponse()
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// RenameWorkerRequest names the current name too, so a stale rename is refused.
type RenameWorkerRequest struct {
	ExpectedName string `json:"expected_name"`
	Name         string `json:"name"`
}

type WorkerRenameReceipt struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func ValidateRenameWorker(r RenameWorkerRequest) error {
	if ValidateCreateWorker(CreateWorkerRequest{Name: r.Name}) != nil || !cleanText(r.ExpectedName, 200) {
		return mutationValidation()
	}
	return nil
}

// RenameWorker changes only the display name; the worker keeps its ID.
func (c *Client) RenameWorker(ctx context.Context, key, worker string, r RenameWorkerRequest) (WorkerRenameReceipt, error) {
	if !validID(worker) || !validMutationKey(key) || ValidateRenameWorker(r) != nil {
		return WorkerRenameReceipt{}, mutationValidation()
	}
	var out WorkerRenameReceipt
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("workers", worker, "rename"), key, r, http.StatusOK, &out); err != nil {
		return WorkerRenameReceipt{}, err
	}
	if out.ID != worker || out.Name != r.Name {
		return WorkerRenameReceipt{}, unknownMutation("invalid_response", "The worker rename receipt was invalid; its outcome is unknown.", http.StatusOK)
	}
	return out, nil
}
