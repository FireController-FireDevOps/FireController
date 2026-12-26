package reviewprovider

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/gitref"
)

// ScheduledRun is one cron-started run of a repository workflow file. File is
// the workflow's file name, which also selects it in the Actions API.
type ScheduledRun struct {
	RunNumber                int64
	Name, File               string
	Status, Conclusion, Link string
	CreatedAt                time.Time
}

// ScheduledRunPage is the newest page of a branch's scheduled runs, newest
// first. Complete says GitHub holds no older ones; otherwise frequent
// schedules may have pushed a rarer workflow off the page.
type ScheduledRunPage struct {
	Runs     []ScheduledRun
	Complete bool
}

const workflowDirectory = ".github/workflows/"

// A workflow file occupies one checkout path component. Bound its UTF-8
// filename to the ordinary 255-byte component limit, not a display label.
const maxWorkflowFilenameBytes = 255

type githubWorkflowRun struct {
	RunNumber  int64   `json:"run_number,required"`
	Name       *string `json:"name"`
	Path       string  `json:"path,required"`
	HeadBranch *string `json:"head_branch"`
	Event      string  `json:"event,required"`
	Status     string  `json:"status,required"`
	Conclusion *string `json:"conclusion,required"`
	CreatedAt  string  `json:"created_at,required"`
	HTMLURL    string  `json:"html_url,required"`
	Repository struct {
		ID int64 `json:"id,required"`
	} `json:"repository,required"`
}

type githubWorkflowRuns struct {
	Total int64               `json:"total_count,required"`
	Runs  []githubWorkflowRun `json:"workflow_runs,required"`
}

func (g *GitHub) workflowRuns(ctx context.Context, repository, path string, repositoryID int64, branch, event string, extra url.Values) (githubWorkflowRuns, error) {
	query := url.Values{"branch": {branch}, "event": {event}}
	for key, values := range extra {
		query[key] = values
	}
	var page githubWorkflowRuns
	if _, err := g.actionsRead(ctx, path, query, &actionsBudget{}, &page); err != nil {
		return githubWorkflowRuns{}, err
	}
	if page.Runs == nil || page.Total < int64(len(page.Runs)) || len(page.Runs) > githubPageSize {
		return githubWorkflowRuns{}, invalidResponse(false, http.StatusOK)
	}
	// Nonempty rows carry their immutable repository ID. An empty result
	// cannot establish that identity from its own payload, so verify the
	// selected name independently before treating the answer as authoritative.
	if len(page.Runs) == 0 {
		if err := g.confirmScheduleRepository(ctx, repository, repositoryID); err != nil {
			return githubWorkflowRuns{}, err
		}
	}
	for _, run := range page.Runs {
		_, stateOK := actionsState(run.Status, run.Conclusion)
		_, createdOK := actionsTime(run.CreatedAt)
		if run.Repository.ID != repositoryID || run.Event != event || run.HeadBranch == nil || *run.HeadBranch != branch || run.RunNumber <= 0 || !stateOK || !createdOK {
			return githubWorkflowRuns{}, invalidResponse(false, http.StatusOK)
		}
	}
	return page, nil
}

// ScheduledRuns reads the newest scheduled runs on one branch; empty results
// require an additional independent immutable repository identity read.
// GitHub starts schedules only on the default branch at the time of the run.
// A former default branch may still have historical scheduled runs.
// https://docs.github.com/en/rest/actions/workflow-runs#list-workflow-runs-for-a-repository
func (g *GitHub) ScheduledRuns(ctx context.Context, repository string, repositoryID int64, branch string) (ScheduledRunPage, error) {
	if !validRepositorySelector(repository) || repositoryID <= 0 || !gitref.ValidBranchName(branch) {
		return ScheduledRunPage{}, invalidSelector()
	}
	// Match ScheduleSettled's getJSON guard before actionsRead dereferences
	// the HTTP client, preserving selector-first and cancellation semantics.
	if ctx == nil || ctx.Err() != nil {
		return ScheduledRunPage{}, providerTransportError(ctx, nil, false)
	}
	if g == nil || g.httpClient == nil || !validBaseURL(g.baseURL) {
		return ScheduledRunPage{}, providerError("provider_unavailable", "The provider adapter is unavailable.", 0, 0, false)
	}
	page, err := g.workflowRuns(ctx, repository, "/repos/"+repository+"/actions/runs", repositoryID, branch, "schedule", url.Values{"per_page": {strconv.Itoa(githubPageSize)}})
	if err != nil {
		return ScheduledRunPage{}, err
	}
	out := ScheduledRunPage{Complete: page.Total == int64(len(page.Runs))}
	for _, raw := range page.Runs {
		file, found := scheduledWorkflowFile(raw.Path, branch)
		if !found {
			// Keep attributable sibling failures visible, but an unknown or
			// unsupported workflow row is not proof of a complete inventory.
			out.Complete = false
			continue
		}
		run := ScheduledRun{RunNumber: raw.RunNumber, Name: file, File: file, Status: raw.Status, Link: raw.HTMLURL}
		if raw.Name != nil && strings.TrimSpace(*raw.Name) != "" {
			run.Name = *raw.Name
		}
		run.Conclusion, _ = actionsState(raw.Status, raw.Conclusion)
		run.CreatedAt, _ = actionsTime(raw.CreatedAt)
		out.Runs = append(out.Runs, run)
	}
	return out, nil
}

// scheduledWorkflowFile preserves literal @ characters in a filename. The
// optional ref suffix belongs to the already-verified head branch, whose name
// can itself contain @ or slashes. A bare workflow filename is also valid.
func scheduledWorkflowFile(path, branch string) (string, bool) {
	file, found := strings.CutPrefix(path, workflowDirectory)
	if !found {
		return "", false
	}
	if name, matched := strings.CutSuffix(file, "@refs/heads/"+branch); matched && validWorkflowFile(name) {
		return name, true
	}
	if name, matched := strings.CutSuffix(file, "@"+branch); matched && validWorkflowFile(name) {
		// A bare file and an unqualified ref can be ambiguous when a branch
		// itself ends in a workflow extension. Do not settle the wrong file.
		if validWorkflowFile(file) {
			return "", false
		}
		return name, true
	}
	if !validWorkflowFile(file) {
		return "", false
	}
	return file, true
}

func validWorkflowFile(file string) bool {
	if file == "" || len(file) > maxWorkflowFilenameBytes || !utf8.ValidString(file) || strings.ContainsAny(file, "/?#%\\") ||
		!(strings.HasSuffix(file, ".yml") || strings.HasSuffix(file, ".yaml")) {
		return false
	}
	// Ordinary spaces are valid filename bytes and are escaped in the URL.
	// Do not admit control characters or encoded path separators.
	for _, r := range file {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ScheduleSettled reports whether a failed scheduled workflow no longer needs
// attention: it was disabled or deleted, or a manual run on the branch passed
// after the failure.
func (g *GitHub) ScheduleSettled(ctx context.Context, repository string, repositoryID int64, branch, file string, failedAt time.Time) (bool, error) {
	if !validRepositorySelector(repository) || repositoryID <= 0 || !gitref.ValidBranchName(branch) || !validWorkflowFile(file) {
		return false, invalidSelector()
	}
	path := "/repos/" + repository + "/actions/workflows/" + url.PathEscape(file)
	var workflow struct {
		State string `json:"state,required"`
	}
	if err := g.getJSON(ctx, path, nil, &workflow); err != nil {
		if failure, ok := err.(*Error); ok && failure.Status == http.StatusNotFound {
			return g.confirmMissingWorkflow(ctx, repository, repositoryID, file)
		}
		return false, err
	}
	switch workflow.State {
	case "deleted", "disabled_fork", "disabled_inactivity", "disabled_manually":
		// Workflow metadata is selected by repository name, not immutable ID.
		// Confirm the named repository has not been replaced before settling.
		err := g.confirmScheduleRepository(ctx, repository, repositoryID)
		return err == nil, err
	case "active":
		// A later completed manual success is still required.
	default:
		return false, invalidResponse(false, http.StatusOK)
	}
	page, err := g.workflowRuns(ctx, repository, path+"/runs", repositoryID, branch, "workflow_dispatch", url.Values{"status": {"success"}, "per_page": {"1"}})
	if err != nil || len(page.Runs) == 0 {
		return false, err
	}
	// The query filter selects candidates, but the actual returned lifecycle
	// must independently prove a completed success before settling the failure.
	run := page.Runs[0]
	conclusion, _ := actionsState(run.Status, run.Conclusion)
	observedFile, found := scheduledWorkflowFile(run.Path, branch)
	if !found || observedFile != file || run.Status != "completed" || conclusion != "success" {
		return false, invalidResponse(false, http.StatusOK)
	}
	passed, _ := actionsTime(run.CreatedAt)
	return passed.After(failedAt), nil
}

// A workflow-only 404 is removal evidence only while the same repository and
// its Actions workflow collection are independently readable. GitHub may
// conceal inaccessible resources with 404; metadata access alone is not an
// Actions permission. Keep both witnesses fresh and bounded.
func (g *GitHub) confirmMissingWorkflow(ctx context.Context, repository string, repositoryID int64, file string) (bool, error) {
	if err := g.confirmScheduleRepository(ctx, repository, repositoryID); err != nil {
		return false, err
	}
	data, headers, status, err := g.requestBytesWithConditional(ctx, http.MethodGet, "/repos/"+repository+"/actions/workflows", url.Values{"per_page": {"1"}}, nil, false)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, statusError(&http.Response{StatusCode: status, Header: headers}, false)
	}
	var page struct {
		Total     int64 `json:"total_count,required"`
		Workflows []struct {
			ID    int64  `json:"id,required"`
			Path  string `json:"path,required"`
			State string `json:"state,required"`
		} `json:"workflows,required"`
	}
	if decodeProviderJSON(data, &page) != nil || page.Workflows == nil || page.Total < 0 || int64(len(page.Workflows)) != min(page.Total, 1) {
		return false, invalidResponse(false, http.StatusOK)
	}
	for _, workflow := range page.Workflows {
		if workflow.ID <= 0 || !validPlainText(workflow.Path, 4096) || strings.TrimSpace(workflow.Path) == "" || workflow.Path == workflowDirectory+file {
			return false, invalidResponse(false, http.StatusOK)
		}
		switch workflow.State {
		case "active", "deleted", "disabled_fork", "disabled_inactivity", "disabled_manually":
		default:
			return false, invalidResponse(false, http.StatusOK)
		}
	}
	if err := ctx.Err(); err != nil {
		return false, providerTransportError(ctx, err, false)
	}
	return true, nil
}

// BranchRepository performs an uncached name-bound read; verify immutable ID
// before relying on a workflow result without an embedded repository identity.
func (g *GitHub) confirmScheduleRepository(ctx context.Context, repository string, repositoryID int64) error {
	resolved, err := g.BranchRepository(ctx, repository)
	if err != nil {
		return err
	}
	if resolved.ID != repositoryID {
		return invalidResponse(false, http.StatusOK)
	}
	return nil
}
