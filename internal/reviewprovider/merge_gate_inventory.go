package reviewprovider

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// MergeGatePull is the open-PR inventory binding. MergeHint is useful only for
// finding a previously published check to invalidate, never for a success.
type MergeGatePull struct {
	Number           int64
	HeadRepositoryID int64
	HeadRef          string
	HeadSHA          string
	BaseRef          string
	BaseSHA          string
	MergeHint        string
	// AuthorID is the GitHub account id that opened the PR, or 0 if GitHub
	// did not say. Login names are never used to match it.
	AuthorID int64
}

type mergeGatePullWire struct {
	Number int64  `json:"number,required"`
	State  string `json:"state,required"`
	Head   struct {
		Ref  string                  `json:"ref,required"`
		SHA  string                  `json:"sha,required"`
		Repo *githubParentRepository `json:"repo,required"`
	} `json:"head,required"`
	Base struct {
		Ref  string                 `json:"ref,required"`
		SHA  string                 `json:"sha,required"`
		Repo githubParentRepository `json:"repo,required"`
	} `json:"base,required"`
	MergeCommitSHA *string `json:"merge_commit_sha"`
	User           *struct {
		ID int64 `json:"id,required"`
	} `json:"user"`
}

// OpenMergeGatePulls supplies a complete, bounded inventory of the repository,
// including unqueued PRs whose previous merge gate status may need revoking.
func (g *GitHub) OpenMergeGatePulls(ctx context.Context, repository Repository) ([]MergeGatePull, error) {
	if repository.ID <= 0 || !validRepositorySelector(repository.FullName) || !validRequiredBranch(repository.DefaultBranch) {
		return nil, invalidSelector()
	}
	path := "/repos/" + repository.FullName + "/pulls"
	query := url.Values{"state": {"open"}, "per_page": {"100"}, "page": {"1"}}
	body, headers, status, err := g.requestBytes(ctx, http.MethodGet, path, query, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, statusError(&http.Response{StatusCode: status, Header: headers}, false)
	}
	if len(headers.Values("Link")) != 0 {
		return nil, providerError("provider_result_capacity", "The merge gate requires a complete open pull inventory within one page.", status, 0, false)
	}
	var rows []mergeGatePullWire
	if decodeProviderJSON(body, &rows) != nil || rows == nil || len(rows) > 100 {
		return nil, invalidResponse(false, status)
	}
	out := make([]MergeGatePull, 0, len(rows))
	seen := make(map[int64]bool, len(rows))
	for _, row := range rows {
		if !validPullNumber(row.Number) || seen[row.Number] || row.State != "open" ||
			row.Base.Repo.ID != repository.ID || !strings.EqualFold(row.Base.Repo.FullName, repository.FullName) ||
			!validRequiredBranch(row.Head.Ref) || !validRequiredBranch(row.Base.Ref) || !lowerCISHA(row.Head.SHA) || !lowerCISHA(row.Base.SHA) {
			return nil, invalidResponse(false, status)
		}
		seen[row.Number] = true
		pull := MergeGatePull{Number: row.Number, HeadRef: row.Head.Ref, HeadSHA: row.Head.SHA, BaseRef: row.Base.Ref, BaseSHA: row.Base.SHA}
		if row.Head.Repo != nil {
			if row.Head.Repo.ID <= 0 || !validRepositorySelector(row.Head.Repo.FullName) ||
				row.Head.Repo.ID == repository.ID && !strings.EqualFold(row.Head.Repo.FullName, repository.FullName) {
				return nil, invalidResponse(false, status)
			}
			pull.HeadRepositoryID = row.Head.Repo.ID
		}
		if row.User != nil {
			if row.User.ID <= 0 {
				return nil, invalidResponse(false, status)
			}
			pull.AuthorID = row.User.ID
		}
		if row.MergeCommitSHA != nil {
			if !lowerCISHA(*row.MergeCommitSHA) {
				return nil, invalidResponse(false, status)
			}
			pull.MergeHint = *row.MergeCommitSHA
		}
		out = append(out, pull)
	}
	return out, nil
}
