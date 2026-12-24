package reviewprovider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// MergedParentPull finds the merged same-repository pull whose head was
// baseRef: the parent of a stacked PR that has since merged. It reads one
// bounded page of closed pulls and returns false when none merged.
func (g *GitHub) MergedParentPull(ctx context.Context, repository, baseRef string) (Pull, bool, error) {
	if !validRepositorySelector(repository) || !validRequiredBranch(baseRef) {
		return Pull{}, false, invalidSelector()
	}
	owner := strings.SplitN(repository, "/", 2)[0]
	query := url.Values{"state": {"closed"}, "head": {owner + ":" + baseRef}, "per_page": {"5"}, "page": {"1"}}
	body, headers, status, err := g.requestBytes(ctx, http.MethodGet, "/repos/"+repository+"/pulls", query, nil)
	if err != nil {
		return Pull{}, false, err
	}
	if status != http.StatusOK {
		return Pull{}, false, statusError(&http.Response{StatusCode: status, Header: headers}, false)
	}
	var candidates []struct {
		Number   int64   `json:"number"`
		MergedAt *string `json:"merged_at"`
	}
	if json.Unmarshal(body, &candidates) != nil {
		return Pull{}, false, invalidResponse(false, status)
	}
	for _, candidate := range candidates {
		if candidate.MergedAt == nil || !validPullNumber(candidate.Number) {
			continue
		}
		pull, raw, err := g.pullWithIdentity(ctx, repository, candidate.Number)
		if err != nil {
			return Pull{}, false, err
		}
		if !pull.Merged || pull.HeadRef != baseRef || raw.Head.Repo == nil || raw.Head.Repo.ID != pull.RepositoryID {
			continue
		}
		return pull, true, nil
	}
	return Pull{}, false, nil
}

// RetargetPull sets an open PR's base branch, as after its parent merged.
// It changes PR metadata only: no commit, merge or push.
func (g *GitHub) RetargetPull(ctx context.Context, repository string, number int64, baseRef string) (Pull, error) {
	if !validRepositorySelector(repository) || !validPullNumber(number) || !validRequiredBranch(baseRef) {
		return Pull{}, invalidSelector()
	}
	encoded, err := json.Marshal(struct {
		Base string `json:"base"`
	}{Base: baseRef})
	if err != nil {
		return Pull{}, invalidSelector()
	}
	var raw githubPull
	if err := g.requestJSON(ctx, http.MethodPatch, "/repos/"+repository+"/pulls/"+strconv.FormatInt(number, 10), nil, encoded, http.StatusOK, &raw); err != nil {
		return Pull{}, err
	}
	pull, err := normalizePull(raw, number)
	if err != nil {
		return Pull{}, invalidResponse(true, http.StatusOK)
	}
	return pull, nil
}

// BranchHead reads one branch's current commit.
func (g *GitHub) BranchHead(ctx context.Context, repository, branch string) (string, error) {
	if !validRepositorySelector(repository) || !validRequiredBranch(branch) {
		return "", invalidSelector()
	}
	var raw struct {
		Name   string `json:"name"`
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := g.getJSON(ctx, "/repos/"+repository+"/branches/"+url.PathEscape(branch), nil, &raw); err != nil {
		return "", err
	}
	if raw.Name != branch || !validSHA(raw.Commit.SHA) {
		return "", invalidResponse(false, http.StatusOK)
	}
	return raw.Commit.SHA, nil
}

// RepositoryPushAllowed reports whether this credential may push to the
// repository, from GitHub's permissions on the repository read.
func (g *GitHub) RepositoryPushAllowed(ctx context.Context, id int64) (string, bool, error) {
	if id <= 0 {
		return "", false, invalidSelector()
	}
	var raw struct {
		FullName    string `json:"full_name"`
		Permissions *struct {
			Push bool `json:"push"`
		} `json:"permissions"`
	}
	if err := g.getJSON(ctx, "/repositories/"+strconv.FormatInt(id, 10), nil, &raw); err != nil {
		return "", false, err
	}
	if raw.Permissions == nil || !validRepositorySelector(raw.FullName) {
		return "", false, invalidResponse(false, http.StatusOK)
	}
	return raw.FullName, raw.Permissions.Push, nil
}

// DispatchWorkflow starts a workflow_dispatch run of one workflow file on a
// branch, with string inputs. GitHub answers 204 and no run id.
func (g *GitHub) DispatchWorkflow(ctx context.Context, repository, workflow, branch string, inputs map[string]string) error {
	if !validRepositorySelector(repository) || !validRequiredBranch(branch) || workflow == "" || strings.ContainsAny(workflow, "/?#%") {
		return invalidSelector()
	}
	body, err := json.Marshal(struct {
		Ref    string            `json:"ref"`
		Inputs map[string]string `json:"inputs,omitempty"`
	}{Ref: branch, Inputs: inputs})
	if err != nil {
		return invalidSelector()
	}
	return g.requestJSON(ctx, http.MethodPost, "/repos/"+repository+"/actions/workflows/"+url.PathEscape(workflow)+"/dispatches", nil, body, http.StatusNoContent, nil)
}

// RerunPullCI reruns a PR's newest run of one workflow for the exact head and
// base, so the run's own check selection is made again. It is how the merge
// gate starts the full race once a PR's reviews close: the light run on the
// same comparison is rerun and now selects full. It reruns only a completed
// run and reports started=false while that run is still going or when no
// run matches. An empty base matches the PR's run on any base.
func (g *GitHub) RerunPullCI(ctx context.Context, repository, workflow string, number int64, head, base string) (started bool, err error) {
	if !validRepositorySelector(repository) || !validPullNumber(number) || !lowerCISHA(head) || base != "" && !lowerCISHA(base) ||
		workflow == "" || strings.ContainsAny(workflow, "/?#%") {
		return false, invalidSelector()
	}
	query := url.Values{"event": {"pull_request"}, "head_sha": {head}, "per_page": {"20"}, "page": {"1"}}
	var page struct {
		Runs []struct {
			ID           int64  `json:"id"`
			RunNumber    int64  `json:"run_number"`
			Status       string `json:"status"`
			Event        string `json:"event"`
			HeadSHA      string `json:"head_sha"`
			PullRequests []struct {
				Number int64 `json:"number"`
				Base   struct {
					SHA string `json:"sha"`
				} `json:"base"`
			} `json:"pull_requests"`
		} `json:"workflow_runs"`
	}
	if err := g.requestJSON(ctx, http.MethodGet, "/repos/"+repository+"/actions/workflows/"+url.PathEscape(workflow)+"/runs", query, nil, http.StatusOK, &page); err != nil {
		return false, err
	}
	var newest int64
	var id int64
	completed := false
	for _, run := range page.Runs {
		if run.Event != "pull_request" || run.HeadSHA != head || run.ID <= 0 || run.RunNumber <= newest {
			continue
		}
		for _, pull := range run.PullRequests {
			if pull.Number == number && (base == "" || pull.Base.SHA == base) {
				newest, id, completed = run.RunNumber, run.ID, run.Status == "completed"
			}
		}
	}
	if id == 0 || !completed {
		return false, nil
	}
	if err := g.requestJSON(ctx, http.MethodPost, "/repos/"+repository+"/actions/runs/"+strconv.FormatInt(id, 10)+"/rerun", nil, nil, http.StatusCreated, nil); err != nil {
		return false, err
	}
	return true, nil
}

// validLabel is a GitHub label name FireController may add or remove.
func validLabel(label string) bool {
	return label != "" && len(label) <= 100 && strings.TrimSpace(label) == label && !strings.ContainsAny(label, "\x00\n\r")
}

// AddPullLabel adds one label to a PR. GitHub creates a label the
// repository lacks, and adding a label the PR already has changes nothing.
func (g *GitHub) AddPullLabel(ctx context.Context, repository string, number int64, label string) error {
	if !validRepositorySelector(repository) || !validPullNumber(number) || !validLabel(label) {
		return invalidSelector()
	}
	body, err := json.Marshal(map[string][]string{"labels": {label}})
	if err != nil {
		return err
	}
	return g.requestJSON(ctx, http.MethodPost, "/repos/"+repository+"/issues/"+strconv.FormatInt(number, 10)+"/labels", nil, body, http.StatusOK, nil)
}

// RemovePullLabel removes one label from a PR; a label it lacks is no error.
func (g *GitHub) RemovePullLabel(ctx context.Context, repository string, number int64, label string) error {
	if !validRepositorySelector(repository) || !validPullNumber(number) || !validLabel(label) {
		return invalidSelector()
	}
	err := g.requestJSON(ctx, http.MethodDelete, "/repos/"+repository+"/issues/"+strconv.FormatInt(number, 10)+"/labels/"+url.PathEscape(label), nil, nil, http.StatusOK, nil)
	var providerErr *Error
	if errors.As(err, &providerErr) && providerErr.Code == "provider_not_found" {
		return nil
	}
	return err
}

// CommitStatusState is the newest state and description of one commit
// status context on a commit, or empty when the commit has none.
func (g *GitHub) CommitStatusState(ctx context.Context, repository, sha, statusContext string) (state, description string, err error) {
	if !validRepositorySelector(repository) || !lowerCISHA(sha) || !validLabel(statusContext) {
		return "", "", invalidSelector()
	}
	var statuses []struct {
		State       string `json:"state"`
		Context     string `json:"context"`
		Description string `json:"description"`
	}
	query := url.Values{"per_page": {"100"}, "page": {"1"}}
	if err := g.requestJSON(ctx, http.MethodGet, "/repos/"+repository+"/commits/"+sha+"/statuses", query, nil, http.StatusOK, &statuses); err != nil {
		return "", "", err
	}
	// GitHub lists a commit's statuses newest first.
	for _, status := range statuses {
		if status.Context == statusContext {
			switch status.State {
			case "pending", "success", "failure", "error":
				return status.State, status.Description, nil
			}
			return "", "", providerError("provider_invalid_response", "The provider returned an unknown commit status state.", 0, 0, false)
		}
	}
	return "", "", nil
}

// PullTestMerge is GitHub's current test merge for an open PR, or empty
// while GitHub has none (not computed yet, or conflicting).
func (g *GitHub) PullTestMerge(ctx context.Context, repository string, number int64) (string, error) {
	if !validRepositorySelector(repository) || !validPullNumber(number) {
		return "", invalidSelector()
	}
	var pull struct {
		State          string  `json:"state"`
		Mergeable      *bool   `json:"mergeable"`
		MergeCommitSHA *string `json:"merge_commit_sha"`
	}
	if err := g.requestJSON(ctx, http.MethodGet, "/repos/"+repository+"/pulls/"+strconv.FormatInt(number, 10), nil, nil, http.StatusOK, &pull); err != nil {
		return "", err
	}
	if pull.State != "open" || pull.Mergeable == nil || !*pull.Mergeable || pull.MergeCommitSHA == nil || !lowerCISHA(*pull.MergeCommitSHA) {
		return "", nil
	}
	return *pull.MergeCommitSHA, nil
}
