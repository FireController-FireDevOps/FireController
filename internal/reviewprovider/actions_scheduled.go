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

func (g *GitHub) workflowRuns(ctx context.Context, path string, repositoryID int64, branch, event string, extra url.Values) (githubWorkflowRuns, error) {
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
	for _, run := range page.Runs {
		_, stateOK := actionsState(run.Status, run.Conclusion)
		_, createdOK := actionsTime(run.CreatedAt)
		if run.Repository.ID != repositoryID || run.Event != event || run.HeadBranch == nil || *run.HeadBranch != branch || run.RunNumber <= 0 || !stateOK || !createdOK {
			return githubWorkflowRuns{}, invalidResponse(false, http.StatusOK)
		}
	}
	return page, nil
}

// ScheduledRuns reads the newest scheduled runs on one branch in one request.
// GitHub starts schedules only on the default branch, so any other branch
// answers an empty complete page.
// https://docs.github.com/en/rest/actions/workflow-runs#list-workflow-runs-for-a-repository
func (g *GitHub) ScheduledRuns(ctx context.Context, repository string, repositoryID int64, branch string) (ScheduledRunPage, error) {
	if !validRepositorySelector(repository) || repositoryID <= 0 || !gitref.ValidBranchName(branch) {
		return ScheduledRunPage{}, invalidSelector()
	}
	page, err := g.workflowRuns(ctx, "/repos/"+repository+"/actions/runs", repositoryID, branch, "schedule", url.Values{"per_page": {strconv.Itoa(githubPageSize)}})
	if err != nil {
		return ScheduledRunPage{}, err
	}
	out := ScheduledRunPage{Complete: page.Total == int64(len(page.Runs))}
	for _, raw := range page.Runs {
		file, found := scheduledWorkflowFile(raw.Path, branch)
		if !found {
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
	if file == "" || len(file) > 100 || !utf8.ValidString(file) || strings.ContainsAny(file, "/?#%\\") ||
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
			return true, nil
		}
		return false, err
	}
	if workflow.State != "active" {
		return true, nil
	}
	page, err := g.workflowRuns(ctx, path+"/runs", repositoryID, branch, "workflow_dispatch", url.Values{"status": {"success"}, "per_page": {"1"}})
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
