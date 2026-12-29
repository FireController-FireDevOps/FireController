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
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

var healthIssueID = regexp.MustCompile(`^health_issue_[0-9a-f]{32}$`)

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
}

type HealthIssueList struct {
	StuckWork               []StuckWork      `json:"stuck_work,omitempty"`
	Page                    *HealthIssuePage `json:"page,omitempty"`
	Visible                 bool             `json:"visible"`
	OperationsHomeProjectID string           `json:"operations_home_project_id,omitempty"`
	OpenCount               int64            `json:"open_count"`
	OpenCriticalCount       int64            `json:"open_critical_count"`
	OperatorsConfigured     bool             `json:"operators_configured"`
	Issues                  []HealthIssue    `json:"issues"`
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

type ReplaceHealthSettingsRequest struct {
	OperationsHomeProjectID string   `json:"operations_home_project_id"`
	Operators               []string `json:"operators"`
}

func ValidHealthIssueID(id string) bool { return healthIssueID.MatchString(id) }

func ValidHealthResolution(id, note string) bool {
	return ValidHealthIssueID(id) && cleanText(note, 300) && strings.IndexFunc(note, unicode.IsControl) < 0
}

// validRetainedHealthWorkerID mirrors the retained-worker identity contract.
// The server remains responsible for active membership and authorization.
func validRetainedHealthWorkerID(worker string) bool {
	return worker != "" && len(worker) <= 4096 && utf8.ValidString(worker) &&
		strings.IndexFunc(worker, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) < 0
}

// ValidHealthReportWorkerID allows opaque retained worker names but preserves
// the client's existing safeguards for a worker carried in a URL segment.
func ValidHealthReportWorkerID(worker string) bool {
	return validRetainedHealthWorkerID(worker) && worker != "." && worker != ".." && !strings.ContainsAny(worker, "/\\%?#")
}

// validRetainedHealthProjectID mirrors core.ValidRetainedProjectID. The server
// separately checks that the project exists and the administrator may set it.
func validRetainedHealthProjectID(id string) bool {
	return id != "" && len(id) <= 128 && utf8.ValidString(id) && id != "." && id != ".." &&
		!strings.ContainsAny(id, "/\\%?#") &&
		strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

func (r ReplaceHealthSettingsRequest) Valid() bool {
	if !validRetainedHealthProjectID(r.OperationsHomeProjectID) || len(r.Operators) > 16 {
		return false
	}
	seen := make(map[string]bool, len(r.Operators))
	for _, worker := range r.Operators {
		// Operators must be able to receive inbox messages (core.ValidMessageReplayID).
		if !validID(worker) || seen[worker] {
			return false
		}
		seen[worker] = true
	}
	if r.Operators == nil {
		r.Operators = []string{}
	}
	encoded, err := json.Marshal(r)
	return err == nil && len(encoded) <= 8<<10
}

// ValidHealthReport validates explicit report arguments. The client checks
// the actual worker separately after substituting its bound worker if needed.
func ValidHealthReport(kind, state, detail, reference string) bool {
	return (kind == "wake_failed" || kind == "wake_stuck" || kind == "controller_fault") &&
		(state == "open" || state == "resolved") && len(detail) <= 2000 &&
		(reference == "" || kind == "controller_fault" && healthReference.MatchString(reference) && !strings.HasPrefix(reference, "fc_admin_"))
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
		return HealthIssueList{}, fail("forbidden", "Instance health is visible to instance administrators and, in the operations home project, to its operator workers and project managers.", "Use an operator worker or a manager credential of the operations home project.", 403)
	}
	if paged && (result.Page == nil || result.Page.NextCursor != "" && result.Page.NextCursor == cursor || len(result.Page.NextCursor) > 4096 || limit > 0 && len(result.Issues) > limit || result.Page.HasMore != (result.Page.NextCursor != "") || result.Page.HasMore && len(result.Issues) == 0) {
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
	if !ValidHealthIssueID(id) {
		return HealthIssue{}, validation()
	}
	var result HealthIssue
	path := c.projectPath("health", "issues", id)
	if err := c.get(ctx, path, nil, true, &result); err != nil {
		return HealthIssue{}, err
	}
	if result.ID != id || !validHealthIssue(result) {
		return HealthIssue{}, invalidResponse()
	}
	return result, nil
}

// ResolveHealthIssue closes one open issue with a short note.
func (c *Client) ResolveHealthIssue(ctx context.Context, key, id, note string) (HealthIssue, error) {
	if !validMutationKey(key) || !ValidHealthResolution(id, note) {
		return HealthIssue{}, mutationValidation()
	}
	var result HealthIssue
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("health", "issues", id, "resolve"), key, map[string]string{"note": note}, http.StatusOK, &result); err != nil {
		return HealthIssue{}, err
	}
	if result.ID != id || result.State != "resolved" {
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

// ReplaceHealthSettings sets the operations home project and its operator
// workers. It needs an instance administrator.
func (c *Client) ReplaceHealthSettings(ctx context.Context, key string, request ReplaceHealthSettingsRequest) (HealthSettings, error) {
	if !validMutationKey(key) || !request.Valid() {
		return HealthSettings{}, mutationValidation()
	}
	if request.Operators == nil {
		request.Operators = []string{}
	}
	var result HealthSettings
	if err := c.mutate(ctx, http.MethodPut, c.projectPath("health", "settings"), key, request, http.StatusOK, &result); err != nil {
		return HealthSettings{}, err
	}
	if !matchesHealthSettingsReceipt(request, result) {
		return HealthSettings{}, unknownMutation("invalid_response", "The service returned invalid health settings; the outcome is unknown.", http.StatusOK)
	}
	return result, nil
}

func matchesHealthSettingsReceipt(request ReplaceHealthSettingsRequest, result HealthSettings) bool {
	if result.OperationsHomeProjectID != request.OperationsHomeProjectID || result.Operators == nil || len(result.Operators) != len(request.Operators) {
		return false
	}
	expected := make(map[string]bool, len(request.Operators))
	for _, worker := range request.Operators {
		expected[worker] = true
	}
	for _, operator := range result.Operators {
		if operator.ProjectID != request.OperationsHomeProjectID || !expected[operator.WorkerID] {
			return false
		}
		delete(expected, operator.WorkerID)
	}
	return len(expected) == 0
}

// HealthTestPushRecovery applies to this delivery, which has no replay receipt.
const HealthTestPushRecovery = "Check the topic for the delivered test notification before retrying. The same key can send another test notification. A daemon restart resets the one-minute cooldown."

// HealthTestPush sends one "FireController test alert" push.
func (c *Client) HealthTestPush(ctx context.Context, key string) (map[string]string, error) {
	if !validMutationKey(key) {
		return nil, mutationValidation()
	}
	var result map[string]string
	err := c.mutate(ctx, http.MethodPost, c.projectPath("health", "test-push"), key, map[string]string{}, http.StatusOK, &result)
	if err == nil && result["outcome"] != "sent" {
		err = unknownMutation("invalid_response", "The service did not confirm test notification delivery; its outcome is unknown.", http.StatusOK)
	}
	if err != nil {
		var failure *Error
		if errors.As(err, &failure) && (failure.OutcomeUnknown || failure.Code == "health_push_failed") {
			safe := *failure
			safe.Action = HealthTestPushRecovery
			err = &safe
		}
		return nil, err
	}
	return result, nil
}

// HealthReport is the result of a worker health report.
type HealthReport struct {
	Outcome  string       `json:"outcome"`
	Issue    *HealthIssue `json:"issue,omitempty"`
	Identity string       `json:"report_identity,omitempty"`
}

// reportProjectID resolves the receipt identity without changing the selected
// mutation path. The authenticated read also accepts publication aliases,
// which are not durable mutation selectors.
func (c *Client) reportProjectID(ctx context.Context) (string, error) {
	var project struct {
		ID           string `json:"id"`
		Handle       string `json:"handle"`
		Name         string `json:"name"`
		RepositoryID int64  `json:"github_repository_id"`
		Repository   string `json:"repository"`
	}
	if err := c.get(ctx, c.projectPath(), nil, true, &project); err != nil {
		return "", err
	}
	selector := c.identity.ProjectID
	if !validID(project.ID) || selector != project.ID && selector != project.Handle {
		return "", invalidResponse()
	}
	return project.ID, nil
}

// HealthReportIdentity reads the canonical destination of a report without
// writing it. Retainers can persist this identity before sending the report.
func (c *Client) HealthReportIdentity(ctx context.Context, worker, kind, reference string) (string, error) {
	if worker == "" {
		worker = c.identity.WorkerID
	}
	if !ValidHealthReportWorkerID(worker) || !ValidHealthReport(kind, "open", "", reference) {
		return "", mutationValidation()
	}
	projectID, err := c.reportProjectID(ctx)
	if err != nil {
		return "", err
	}
	_, identity := healthidentity.Report(projectID, worker, kind, reference)
	return identity, nil
}

// ReportHealthIssue opens or resolves a worker's wake_failed, wake_stuck or
// controller_fault issue. A repeated open only bumps the one open issue; a
// controller_fault reference (one FireController ID) makes it its own issue.
func (c *Client) ReportHealthIssue(ctx context.Context, key, worker, kind, state, detail, reference string) (HealthReport, error) {
	return c.reportHealthIssue(ctx, key, worker, kind, state, detail, reference, "")
}

// ReportHealthIssueForIdentity refuses to send if the authenticated project
// and worker no longer name the retained report, even after a profile change.
func (c *Client) ReportHealthIssueForIdentity(ctx context.Context, key, worker, kind, state, detail, reference, expectedIdentity string) (HealthReport, error) {
	if expectedIdentity == "" {
		return HealthReport{}, mutationValidation()
	}
	return c.reportHealthIssue(ctx, key, worker, kind, state, detail, reference, expectedIdentity)
}

func (c *Client) reportHealthIssue(ctx context.Context, key, worker, kind, state, detail, reference, expectedIdentity string) (HealthReport, error) {
	if worker == "" {
		worker = c.identity.WorkerID
	}
	if !validMutationKey(key) || !ValidHealthReportWorkerID(worker) || !ValidHealthReport(kind, state, detail, reference) {
		return HealthReport{}, mutationValidation()
	}
	projectID, err := c.reportProjectID(ctx)
	if err != nil {
		return HealthReport{}, err
	}
	_, identity := healthidentity.Report(projectID, worker, kind, reference)
	if expectedIdentity != "" && identity != expectedIdentity {
		return HealthReport{}, fail("health_report_target_changed", "The retained health report belongs to a different project or worker.", "Restore the original report binding before retrying.", 0)
	}
	body := map[string]string{"state": state, "detail": detail}
	if reference != "" {
		body["reference"] = reference
	}
	var result HealthReport
	path := c.projectPath("workers", worker, "health-issues", kind)
	if expectedIdentity != "" {
		// Use the immutable project ID from the guarded read, not a handle
		// that might be rebound between reading and sending the mutation.
		path = []string{"api", "v1", "projects", projectID, "workers", worker, "health-issues", kind}
	}
	if err := c.mutate(ctx, http.MethodPut, path, key, body, http.StatusOK, &result); err != nil {
		return HealthReport{}, err
	}
	unchangedResolution := state == "resolved" && result.Outcome == "unchanged" && result.Issue == nil
	issue := result.Issue
	confirmed := result.Outcome == state && issue != nil && ValidHealthIssueID(issue.ID) &&
		issue.Kind == kind && result.Identity == identity && issue.State == state
	if !unchangedResolution && !confirmed {
		return HealthReport{}, unknownMutation("invalid_response", "The service returned an invalid health report receipt; its outcome is unknown.", http.StatusOK)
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
