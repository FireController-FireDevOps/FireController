package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

var healthIssueID = regexp.MustCompile(`^health_issue_[0-9a-f]{32}$`)
var healthEntityID = regexp.MustCompile(`^(project|worker)_[0-9a-f]{32}$`)

// healthReference is one FireController ID naming what a controller_fault is about.
var healthReference = regexp.MustCompile(`^[a-z]+(_[a-z]+)*_[0-9a-f]{32}$`)

// HealthIssue is one instance health issue as the service reports it.
type HealthIssue struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Subject        string `json:"subject,omitempty"`
	Severity       string `json:"severity"`
	State          string `json:"state"`
	FirstSeenAt    string `json:"first_seen_at"`
	LastSeenAt     string `json:"last_seen_at"`
	Occurrences    int64  `json:"occurrences"`
	Detail         string `json:"detail"`
	ResolvedAt     string `json:"resolved_at,omitempty"`
	ResolutionNote string `json:"resolution_note,omitempty"`
	NotifiedAt     string `json:"notified_at,omitempty"`
	Reminders      int    `json:"reminders"`
	LastReminderAt string `json:"last_reminder_at,omitempty"`
	LastPushAt     string `json:"last_push_at,omitempty"`
	// Triage is a controller_fault's evidence bundle, read with HealthIssue.
	Triage *HealthTriage `json:"triage,omitempty"`
}

// HealthTriage is gathered by plain lookups when the issue is read: GitHub's
// and CodeRabbit's last answers for the PR, recent deploys, the same fault
// earlier this week, matching log lines and a rule-based likely cause.
type HealthTriage struct {
	Reference       string   `json:"reference,omitempty"`
	PullNumber      int64    `json:"pull_number,omitempty"`
	Channel         string   `json:"channel,omitempty"`
	FaultClass      string   `json:"fault_class,omitempty"`
	LikelyCause     string   `json:"likely_cause"`
	GitHubAnswers   []string `json:"github_answers"`
	ReviewAnswers   []string `json:"review_answers"`
	Deploys         []string `json:"deploys"`
	EarlierThisWeek []string `json:"earlier_this_week"`
	LogLines        []string `json:"log_lines"`
}

type HealthIssueList struct {
	Visible                 bool             `json:"visible"`
	OperationsHomeProjectID string           `json:"operations_home_project_id,omitempty"`
	OperatorsConfigured     bool             `json:"operators_configured"`
	Issues                  []HealthIssue    `json:"issues"`
	StuckWork               []StuckWork      `json:"stuck_work,omitempty"` // Read with StuckWork.
	Page                    *HealthIssuePage `json:"page,omitempty"`
}

type HealthIssuePage struct {
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitempty"`
}

type HealthOperator struct {
	ProjectID string `json:"project_id"`
	WorkerID  string `json:"worker_id"`
}

type HealthSettings struct {
	OperationsHomeProjectID string           `json:"operations_home_project_id"`
	Operators               []HealthOperator `json:"operators"`
	PushConfigured          bool             `json:"push_configured"`
	UpdatedAt               string           `json:"updated_at,omitempty"`
}

func validHealthIssue(i HealthIssue) bool {
	return healthIssueID.MatchString(i.ID) && i.Kind != "" && (i.Severity == "warning" || i.Severity == "critical") && (i.State == "open" || i.State == "resolved") && i.Occurrences >= 1
}

// HealthIssues lists open issues, or recent issues of every state with all.
func (c *Client) HealthIssues(ctx context.Context, all bool, limit int) (HealthIssueList, error) {
	return c.healthIssues(ctx, all, limit, false, "")
}

// HealthIssuesPage reads one page of operator-visible issues. Pass an empty
// cursor for the first page and reuse NextCursor with the same state filter.
func (c *Client) HealthIssuesPage(ctx context.Context, all bool, limit int, cursor string) (HealthIssueList, error) {
	return c.healthIssues(ctx, all, limit, true, cursor)
}

func (c *Client) healthIssues(ctx context.Context, all bool, limit int, paged bool, cursor string) (HealthIssueList, error) {
	if limit < 0 || limit > 100 {
		return HealthIssueList{}, validation()
	}
	q := url.Values{}
	if all {
		q.Set("state", "all")
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if paged {
		if len(cursor) > 4096 {
			return HealthIssueList{}, validation()
		}
		q.Set("pagination", "cursor-v1")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
	}
	var result HealthIssueList
	if err := c.get(ctx, c.projectPath("health", "issues"), q, true, &result); err != nil {
		return HealthIssueList{}, err
	}
	if result.Issues == nil {
		return HealthIssueList{}, invalidResponse()
	}
	if !result.Visible {
		return HealthIssueList{}, fail("forbidden", "Instance health is visible to instance administrators and the operations home project's managers from any project, and in that project to its operator workers.", "Use an operator worker or a manager credential of the operations home project.", 403)
	}
	if paged && (result.Page == nil || len(result.Page.NextCursor) > 4096 || result.Page.NextCursor != "" && result.Page.NextCursor == cursor || limit > 0 && len(result.Issues) > limit || result.Page.HasMore != (result.Page.NextCursor != "") || result.Page.HasMore && len(result.Issues) == 0) {
		return HealthIssueList{}, invalidResponse()
	}
	for _, issue := range result.Issues {
		if !validHealthIssue(issue) {
			return HealthIssueList{}, invalidResponse()
		}
	}
	return result, nil
}

func (c *Client) HealthIssue(ctx context.Context, id string) (HealthIssue, error) {
	if !healthIssueID.MatchString(id) {
		return HealthIssue{}, validation()
	}
	var result HealthIssue
	path := c.projectPath("health", "issues", id)
	err := c.get(ctx, path, url.Values{"triage": {"true"}}, true, &result)
	var failure *Error
	if errors.As(err, &failure) && failure.Status == http.StatusBadRequest && failure.Code == "validation_failed" {
		// A service that predates triage refuses the opt-in; read the original shape.
		result = HealthIssue{}
		err = c.get(ctx, path, nil, true, &result)
	}
	if err != nil {
		return HealthIssue{}, err
	}
	if result.ID != id || !validHealthIssue(result) {
		return HealthIssue{}, invalidResponse()
	}
	return result, nil
}

// ResolveHealthIssue closes one open issue with a short note.
func (c *Client) ResolveHealthIssue(ctx context.Context, key, id, note string) (HealthIssue, error) {
	if !validMutationKey(key) || !healthIssueID.MatchString(id) || strings.TrimSpace(note) == "" || strings.TrimSpace(note) != note || len(note) > 300 {
		return HealthIssue{}, mutationValidation()
	}
	var result HealthIssue
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("health", "issues", id, "resolve"), key, map[string]string{"note": note}, http.StatusOK, &result); err != nil {
		return HealthIssue{}, err
	}
	if result.ID != id || result.State != "resolved" || !validHealthIssue(result) {
		return HealthIssue{}, unknownMutation("invalid_response", "The service returned an invalid health issue receipt; its outcome is unknown.", http.StatusOK)
	}
	return result, nil
}

func (c *Client) HealthSettings(ctx context.Context) (HealthSettings, error) {
	var result HealthSettings
	if err := c.get(ctx, c.projectPath("health", "settings"), nil, true, &result); err != nil {
		return HealthSettings{}, err
	}
	if result.Operators == nil {
		return HealthSettings{}, invalidResponse()
	}
	return result, nil
}

// HealthPhoneAlert is one alert FireController sent to the operators' phone.
type HealthPhoneAlert struct {
	ID       int64  `json:"id"`
	SentAt   string `json:"sent_at"`
	Title    string `json:"title"`
	Priority string `json:"priority"`
	Body     string `json:"body"`
	IssueID  string `json:"issue_id,omitempty"`
}

type HealthPhoneAlertList struct {
	Items []HealthPhoneAlert `json:"items"`
}

// HealthPhoneAlerts lists the alerts sent to the operators' phone, newest first.
func (c *Client) HealthPhoneAlerts(ctx context.Context, limit int) (HealthPhoneAlertList, error) {
	if limit < 0 || limit > 200 {
		return HealthPhoneAlertList{}, validation()
	}
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var result HealthPhoneAlertList
	if err := c.get(ctx, c.projectPath("health", "phone-alerts"), q, true, &result); err != nil {
		return HealthPhoneAlertList{}, err
	}
	if result.Items == nil || len(result.Items) > 200 || limit > 0 && len(result.Items) > limit {
		return HealthPhoneAlertList{}, invalidResponse()
	}
	for _, alert := range result.Items {
		if alert.ID < 1 || !validTimestamp(alert.SentAt) || alert.Title == "" {
			return HealthPhoneAlertList{}, invalidResponse()
		}
	}
	return result, nil
}

// HealthTestPush sends one "FireController test alert" push.
func (c *Client) HealthTestPush(ctx context.Context, key string) (map[string]string, error) {
	if !validMutationKey(key) {
		return nil, mutationValidation()
	}
	var result map[string]string
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("health", "test-push"), key, map[string]string{}, http.StatusOK, &result); err != nil {
		return nil, err
	}
	if result["outcome"] != "sent" {
		return nil, unknownMutation("invalid_response", "The test alert receipt was invalid. Delivery is unknown.", http.StatusOK)
	}
	return result, nil
}

// HealthReport is the result of a worker health report.
type HealthReport struct {
	Identity string       `json:"report_identity,omitempty"`
	Outcome  string       `json:"outcome"`
	Issue    *HealthIssue `json:"issue,omitempty"`
}

// healthReportProjectID reads the immutable project through this authenticated
// selection. A saved local profile may resolve its exact handle, but aliases
// and a connector's mismatched project are not mutation targets.
func (c *Client) healthReportProjectID(ctx context.Context) (string, error) {
	var project ProjectSummary
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath(), nil, true, "", nil, http.StatusOK, false, &project, 8<<10, decodeResponse); err != nil {
		return "", err
	}
	selector := c.identity.ProjectID
	if !healthEntityID.MatchString(project.ID) || !strings.HasPrefix(project.ID, "project_") ||
		selector != project.ID && (c.credentialFile == "" || !handlePattern.MatchString(selector) || selector != project.Handle) {
		return "", invalidResponse()
	}
	return project.ID, nil
}

func validHealthReportInput(worker, kind, state, detail, reference string) bool {
	return healthEntityID.MatchString(worker) && strings.HasPrefix(worker, "worker_") &&
		(kind == "wake_failed" || kind == "wake_stuck" || kind == "controller_fault") &&
		(state == "open" || state == "resolved") && len(detail) <= 2000 &&
		(reference == "" || kind == "controller_fault" && healthReference.MatchString(reference))
}

// HealthReportIdentity reads the canonical destination without writing it.
func (c *Client) HealthReportIdentity(ctx context.Context, worker, kind, reference string) (string, error) {
	if worker == "" {
		worker = c.identity.WorkerID
	}
	if !validHealthReportInput(worker, kind, "open", "", reference) || strings.HasPrefix(reference, "fc_admin_") {
		return "", mutationValidation()
	}
	projectID, err := c.healthReportProjectID(ctx)
	if err != nil {
		return "", err
	}
	_, identity := healthidentity.Report(projectID, worker, kind, reference)
	return identity, nil
}

// ReportHealthIssue opens or resolves a worker's wake_failed, wake_stuck or
// controller_fault issue. Repeated opens bump that one open issue.
func (c *Client) ReportHealthIssue(ctx context.Context, key, worker, kind, state, detail, reference string) (HealthReport, error) {
	return c.reportHealthIssue(ctx, key, worker, kind, state, detail, reference, "")
}

// ReportHealthIssueForIdentity refuses to send if the authenticated project
// and worker no longer name the retained report, even after a profile change.
func (c *Client) ReportHealthIssueForIdentity(ctx context.Context, key, worker, kind, state, detail, reference, expectedIdentity string) (HealthReport, error) {
	if expectedIdentity == "" || strings.HasPrefix(reference, "fc_admin_") {
		return HealthReport{}, mutationValidation()
	}
	return c.reportHealthIssue(ctx, key, worker, kind, state, detail, reference, expectedIdentity)
}

func (c *Client) reportHealthIssue(ctx context.Context, key, worker, kind, state, detail, reference, expectedIdentity string) (HealthReport, error) {
	if worker == "" {
		worker = c.identity.WorkerID
	}
	if !validMutationKey(key) || !validHealthReportInput(worker, kind, state, detail, reference) {
		return HealthReport{}, mutationValidation()
	}
	path := c.projectPath("workers", worker, "health-issues", kind)
	if expectedIdentity != "" {
		projectID, err := c.healthReportProjectID(ctx)
		if err != nil {
			return HealthReport{}, err
		}
		_, identity := healthidentity.Report(projectID, worker, kind, reference)
		if identity != expectedIdentity {
			return HealthReport{}, fail("health_report_target_changed", "The retained health report belongs to a different project or worker.", "Restore the original report binding before retrying.", 0)
		}
		// Pin the authenticated immutable ID, not a handle that could be rebound.
		path = []string{"api", "v1", "projects", projectID, "workers", worker, "health-issues", kind}
	}
	body := map[string]string{"state": state, "detail": detail}
	if reference != "" {
		body["reference"] = reference
	}
	var result HealthReport
	if expectedIdentity == "" {
		if err := c.mutate(ctx, http.MethodPut, path, key, body, http.StatusOK, &result); err != nil {
			return HealthReport{}, err
		}
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			return HealthReport{}, mutationValidation()
		}
		if err := c.requestWithCapabilities(ctx, http.MethodPut, path, nil, true, key, encoded, http.StatusOK, true, &result, maxResponseBytes, decodeResponse, nil, requestTimeout, readFacts{healthReportIdentity: true}); err != nil {
			return HealthReport{}, err
		}
		if result.Identity != expectedIdentity {
			return HealthReport{}, unknownMutation("invalid_response", "The service did not confirm the retained report identity; its outcome is unknown.", http.StatusOK)
		}
	}
	if result.Outcome == "unchanged" && state == "resolved" && result.Issue == nil {
		return result, nil
	}
	if result.Outcome != state || result.Issue == nil || !validHealthIssue(*result.Issue) || result.Issue.Kind != kind || result.Issue.State != state {
		return HealthReport{}, unknownMutation("invalid_response", "The service returned an invalid health report receipt; its outcome is unknown.", http.StatusOK)
	}
	return result, nil
}
