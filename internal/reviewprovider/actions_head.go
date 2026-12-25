package reviewprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/gitref"
)

// namedRunPull records a single explicit Actions association. Missing, malformed,
// or ambiguous metadata is not an attribution witness.
type namedRunPull struct {
	number, baseRepositoryID int64
	head, base, baseRef      string
}

func actionsRunPull(raw githubActionsRun) namedRunPull {
	if raw.Event != "pull_request" {
		return namedRunPull{}
	}
	type pullRef struct {
		SHA  string `json:"sha"`
		Ref  string `json:"ref"`
		Repo struct {
			ID int64 `json:"id"`
		} `json:"repo"`
	}
	var rows []struct {
		Number int64   `json:"number"`
		Head   pullRef `json:"head"`
		Base   pullRef `json:"base"`
	}
	if decodeProviderJSON(raw.pullRequests, &rows) != nil || len(rows) != 1 {
		return namedRunPull{}
	}
	pull := rows[0]
	if !validPullNumber(pull.Number) || pull.Base.Repo.ID != raw.Repository.ID ||
		pull.Head.SHA != raw.HeadSHA || !lowerCISHA(pull.Base.SHA) || !validRequiredBranch(pull.Base.Ref) {
		return namedRunPull{}
	}
	return namedRunPull{pull.Number, pull.Base.Repo.ID, pull.Head.SHA, pull.Base.SHA, pull.Base.Ref}
}

func (r ActionsHeadRun) attributesNamedPull(target CITarget) bool {
	return r.namedPull == (namedRunPull{target.PullNumber, target.RepositoryID, target.HeadSHA, target.BaseSHA, target.BaseRef})
}

// mainJobPullAssociation is informational. It never supplies named-wait
// attribution or required status credit. Zero means no PR association was supplied.
const (
	mainJobPullMixed   int64 = -1
	mainJobPullUnknown int64 = -2
)

func mainJobPullAssociation(raw githubActionsRun) int64 {
	if raw.Event != "pull_request" && raw.Event != "push" {
		return 0
	}
	body := bytes.TrimSpace(raw.pullRequests)
	if len(body) == 0 || bytes.Equal(body, []byte("null")) {
		return 0
	}
	var rows []struct {
		Number int64 `json:"number"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return mainJobPullUnknown
	}
	var number int64
	mixed := false
	for _, row := range rows {
		if !validPullNumber(row.Number) {
			return mainJobPullUnknown
		}
		if number == 0 {
			number = row.Number
		} else if number != row.Number {
			mixed = true
		}
	}
	if mixed {
		return mainJobPullMixed
	}
	return number
}

type ActionsHeadRun struct {
	mainJobPull                                                       int64
	namedPull                                                         namedRunPull
	HeadBranch                                                        string `json:"-"`
	ID, CheckSuiteID, WorkflowID, RunNumber, RunAttempt, RepositoryID int64
	Repository, HeadSHA, Event, Status, Conclusion                    string
	CreatedAt, UpdatedAt                                              time.Time
}

// ActionsHeadInventory is a complete bounded selected-head inventory, not a
// latest-run, event-applicability, required-check, or passing-CI verdict.
type ActionsHeadInventory struct {
	Repository   string
	HeadSHA      string
	RepositoryID int64
	ObservedAt   time.Time
	Runs         []ActionsHeadRun
}

// ActionsRunsForHead retains all workflows, suites, events and current rerun
// attempt facts returned for the exact commit. A suite filter would hide a
// newer run in another suite, so only head_sha is fixed on every page.
// GitHub caps filtered results at 1,000; that boundary remains unproven here.
// https://docs.github.com/en/rest/actions/workflow-runs#list-workflow-runs-for-a-repository
// https://docs.github.com/en/actions/reference/workflows-and-actions/variables#default-environment-variables
func (g *GitHub) ActionsRunsForHead(ctx context.Context, repository string, repositoryID int64, head string) (ActionsHeadInventory, error) {
	if ctx == nil || !validRepositorySelector(repository) || repositoryID <= 0 || !validSHA(head) || strings.ToLower(head) != head {
		return ActionsHeadInventory{}, invalidSelector()
	}
	if g == nil || g.httpClient == nil || !validBaseURL(g.baseURL) {
		return ActionsHeadInventory{}, providerError("provider_unavailable", "The provider adapter is unavailable.", 0, 0, false)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rows, err := g.actionsHeadRuns(ctx, "/repos/"+repository+"/actions/runs", repository, repositoryID, head, &actionsBudget{})
	if err != nil {
		return ActionsHeadInventory{}, err
	}
	if ctx.Err() != nil {
		return ActionsHeadInventory{}, providerError("provider_unavailable", "The provider request was canceled.", 0, 0, false)
	}
	return ActionsHeadInventory{Repository: repository, RepositoryID: repositoryID, HeadSHA: head, ObservedAt: time.Now().UTC(), Runs: rows}, nil
}

func (g *GitHub) actionsHeadRuns(ctx context.Context, path, repository string, repositoryID int64, head string, budget *actionsBudget) ([]ActionsHeadRun, error) {
	rows := make([]ActionsHeadRun, 0)
	seen := make(map[int64]ActionsHeadRun)
	numbers := make(map[[2]int64]bool)
	total := int64(-1)
	fixed := url.Values{"head_sha": {head}}
	for page := int64(1); ; page++ {
		budget.pages++
		if budget.pages > githubMaxPages {
			return nil, invalidResponse(false, http.StatusOK)
		}
		query := url.Values{"head_sha": {head}, "page": {strconv.FormatInt(page, 10)}, "per_page": {strconv.Itoa(githubPageSize)}}
		var envelope struct {
			Total int64              `json:"total_count,required"`
			Runs  []githubActionsRun `json:"workflow_runs,required"`
		}
		headers, err := g.actionsRead(ctx, path, query, budget, &envelope)
		if err != nil {
			return nil, err
		}
		budget.items += len(envelope.Runs)
		if envelope.Runs == nil || len(envelope.Runs) > githubPageSize || budget.items > githubMaxItems || envelope.Total < int64(len(envelope.Runs)) || envelope.Total > githubMaxItems {
			return nil, invalidResponse(false, http.StatusOK)
		}
		countChanged := total >= 0 && total != envelope.Total
		total = envelope.Total
		pageSeen := make(map[int64]bool, len(envelope.Runs))
		for _, raw := range envelope.Runs {
			if !validActionsRun(raw, repository, head, raw.CheckSuiteID) || raw.Repository.ID != repositoryID || pageSeen[raw.ID] {
				return nil, invalidResponse(false, http.StatusOK)
			}
			pageSeen[raw.ID] = true
			created, _ := actionsTime(raw.CreatedAt)
			updated, _ := actionsTime(raw.UpdatedAt)
			conclusion, _ := actionsState(raw.Status, raw.Conclusion)
			// Missing branch metadata is unattributed. Keep valid supplied names
			// exact; never repair or infer a name from the selected head.
			branch := ""
			if raw.HeadBranch != nil {
				branch = *raw.HeadBranch
				if branch != "" && !gitref.ValidBranchName(branch) {
					return nil, invalidResponse(false, http.StatusOK)
				}
			}
			row := ActionsHeadRun{ID: raw.ID, CheckSuiteID: raw.CheckSuiteID, WorkflowID: raw.WorkflowID, RunNumber: raw.RunNumber, RunAttempt: raw.RunAttempt, RepositoryID: raw.Repository.ID, Repository: raw.Repository.FullName, HeadSHA: raw.HeadSHA, HeadBranch: branch, namedPull: actionsRunPull(raw), mainJobPull: mainJobPullAssociation(raw), Event: raw.Event, Status: raw.Status, Conclusion: conclusion, CreatedAt: created, UpdatedAt: updated}
			if prior, duplicate := seen[raw.ID]; duplicate {
				// An identical record on a later page can move across the page
				// boundary during count drift. Still validate the entire page and
				// its selector below before reporting the inventory incomplete.
				comparison := row
				prior.namedPull, comparison.namedPull = namedRunPull{}, namedRunPull{}
				prior.mainJobPull, comparison.mainJobPull = 0, 0
				if countChanged && prior == comparison {
					continue
				}
				return nil, invalidResponse(false, http.StatusOK)
			}
			number := [2]int64{raw.WorkflowID, raw.RunNumber}
			if numbers[number] {
				return nil, invalidResponse(false, http.StatusOK)
			}
			seen[raw.ID], numbers[number] = row, true
			rows = append(rows, row)
		}
		next, more, err := nextPageWithQuery(headers.Values("Link"), g.baseURL, path, page, fixed)
		if err != nil || more && (next != page+1 || len(envelope.Runs) == 0 || int64(len(envelope.Runs)) >= envelope.Total) {
			return nil, invalidResponse(false, http.StatusOK)
		}
		if countChanged || total >= 1000 {
			return nil, ciInventoryIncomplete()
		}
		if more && int64(len(rows)) >= total {
			return nil, invalidResponse(false, http.StatusOK)
		}
		if !more {
			if int64(len(rows)) != total {
				return nil, invalidResponse(false, http.StatusOK)
			}
			return rows, nil
		}
	}
}
