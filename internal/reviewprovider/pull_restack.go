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
	if err := ctx.Err(); err != nil {
		return "", providerTransportError(ctx, err, false)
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

// RerunPullCI is the merge gate's exact-comparison rerun. A run whose name
// states another base validated an older merge, whatever its PR association
// says now. A run that states none still counts, because workflows on older
// branches do not name it and the gate proves the merge itself afterwards. The
// full-CI runner additionally needs evidence of the run that reported its
// status.
func (g *GitHub) RerunPullCI(ctx context.Context, repository, workflow string, number int64, head, base string) (bool, error) {
	if !validPullCI(repository, workflow, number, head) || !lowerCISHA(base) {
		return false, invalidSelector()
	}
	page, err := g.pullCIRuns(ctx, repository, workflow, head)
	if err != nil {
		return false, err
	}
	var newest pullCIRun
	for _, run := range page.Runs {
		if same, named := run.namesBase(base); named && !same {
			continue
		}
		if run.matches(number, head, base, "") && run.RunNumber > newest.RunNumber {
			newest = run
		}
	}
	if newest.ID == 0 {
		return false, ErrNoFullCIRun
	}
	return g.rerunPullRun(ctx, repository, newest)
}

type pullCIRun struct {
	ID           int64   `json:"id"`
	RunNumber    int64   `json:"run_number"`
	RunAttempt   int64   `json:"run_attempt"`
	Path         string  `json:"path"`
	DisplayTitle string  `json:"display_title"`
	Status       *string `json:"status"`
	Event        string  `json:"event"`
	HeadSHA      string  `json:"head_sha"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
	PullRequests *[]struct {
		Number int64 `json:"number"`
		Base   struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"base"`
	} `json:"pull_requests"`
}

func (r pullCIRun) matches(number int64, head, base, ref string) bool {
	if r.Event != "pull_request" || r.HeadSHA != head || r.ID <= 0 || r.RunNumber <= 0 || r.PullRequests == nil {
		return false
	}
	for _, pr := range *r.PullRequests {
		if pr.Number == number && pr.Base.SHA == base && (ref == "" || pr.Base.Ref == ref) {
			return true
		}
	}
	return false
}

// namesBase reads the event's base from the run name's base-<sha> words. It
// stays with the original comparison, unlike the run's PR association, which
// GitHub can update when the base moves.
func (r pullCIRun) namesBase(base string) (same, named bool) {
	same = true
	for field := range strings.FieldsSeq(r.DisplayTitle) {
		if sha, ok := strings.CutPrefix(field, "base-"); ok && lowerCISHA(sha) {
			same, named = same && sha == base, true
		}
	}
	return same && named, named
}

type pullCIRunPage struct {
	Total int         `json:"total_count"`
	Runs  []pullCIRun `json:"workflow_runs"`
}

func validPullCI(repository, workflow string, number int64, head string) bool {
	return validRepositorySelector(repository) && validPullNumber(number) && lowerCISHA(head) &&
		workflow != "" && !strings.ContainsAny(workflow, "/?#%")
}

func (g *GitHub) pullCIRuns(ctx context.Context, repository, workflow, head string) (pullCIRunPage, error) {
	query := url.Values{"event": {"pull_request"}, "head_sha": {head}, "per_page": {"20"}, "page": {"1"}}
	var page pullCIRunPage
	err := g.requestJSON(ctx, http.MethodGet, "/repos/"+repository+"/actions/workflows/"+url.PathEscape(workflow)+"/runs", query, nil, http.StatusOK, &page)
	return page, err
}

func (r pullCIRun) completed() bool {
	return r.Status != nil && *r.Status == "completed"
}

func (g *GitHub) rerunPullRun(ctx context.Context, repository string, run pullCIRun) (bool, error) {
	if run.ID <= 0 || !run.completed() {
		return false, nil
	}
	if err := g.requestJSON(ctx, http.MethodPost, "/repos/"+repository+"/actions/runs/"+strconv.FormatInt(run.ID, 10)+"/rerun", nil, nil, http.StatusCreated, nil); err != nil {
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

// CommitStatus identifies both the result and the run that posted it.
type CommitStatus struct {
	Context     string  `json:"context"`
	State       string  `json:"state"`
	Description string  `json:"description"`
	TargetURL   *string `json:"target_url"`
	CreatedAt   string  `json:"created_at"`
}

// LatestCommitStatus returns the newest report for one context, or a zero
// value when the commit has no such status.
func (g *GitHub) LatestCommitStatus(ctx context.Context, repository, sha, statusContext string) (CommitStatus, error) {
	if !validRepositorySelector(repository) || !lowerCISHA(sha) || !validLabel(statusContext) {
		return CommitStatus{}, invalidSelector()
	}
	var statuses []struct {
		Context     string  `json:"context"`
		State       string  `json:"state"`
		Description *string `json:"description"`
		TargetURL   *string `json:"target_url"`
		CreatedAt   string  `json:"created_at"`
	}
	if err := g.getPages(ctx, "/repos/"+repository+"/commits/"+sha+"/statuses", &statuses); err != nil {
		return CommitStatus{}, err
	}
	// GitHub lists a commit's statuses newest first.
	for _, status := range statuses {
		if strings.EqualFold(status.Context, statusContext) {
			switch status.State {
			case "pending", "success", "failure", "error":
				result := CommitStatus{
					Context: status.Context, State: status.State,
					TargetURL: status.TargetURL, CreatedAt: status.CreatedAt,
				}
				if status.Description != nil {
					result.Description = *status.Description
				}
				return result, nil
			}
			return CommitStatus{}, providerError("provider_invalid_response", "The provider returned an unknown commit status state.", 0, 0, false)
		}
	}
	return CommitStatus{}, nil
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
