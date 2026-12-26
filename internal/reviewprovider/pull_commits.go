package reviewprovider

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// PullCommit is one commit of a PR as GitHub links it to accounts. An ID of 0
// means GitHub linked no account. Verified is GitHub's signature verdict.
type PullCommit struct {
	SHA         string
	AuthorID    int64
	CommitterID int64
	Verified    bool
}

type pullCommitWire struct {
	SHA    string `json:"sha,required"`
	Commit struct {
		Verification *struct {
			Verified bool `json:"verified,required"`
		} `json:"verification"`
	} `json:"commit,required"`
	Author *struct {
		ID int64 `json:"id,required"`
	} `json:"author"`
	Committer *struct {
		ID int64 `json:"id,required"`
	} `json:"committer"`
}

// pullCommitLimit is GitHub's own cap on the PR commits listing. A PR with
// that many commits may have more, so the list is refused as incomplete.
const pullCommitLimit = 250

// PullCommits lists every commit of an open PR, oldest first, and refuses an
// incomplete list: one that reaches GitHub's cap or does not end at head.
func (g *GitHub) PullCommits(ctx context.Context, repository Repository, number int64, head string) ([]PullCommit, error) {
	if repository.ID <= 0 || !validRepositorySelector(repository.FullName) || !validPullNumber(number) || !lowerCISHA(head) {
		return nil, invalidSelector()
	}
	path := "/repos/" + repository.FullName + "/pulls/" + strconv.FormatInt(number, 10) + "/commits"
	var out []PullCommit
	seen := make(map[string]bool)
	for page := 1; page <= 3; page++ {
		query := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		body, headers, status, err := g.requestBytes(ctx, http.MethodGet, path, query, nil)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, statusError(&http.Response{StatusCode: status, Header: headers}, false)
		}
		var rows []pullCommitWire
		if decodeProviderJSON(body, &rows) != nil || rows == nil || len(rows) > 100 {
			return nil, invalidResponse(false, status)
		}
		for _, row := range rows {
			if !lowerCISHA(row.SHA) || seen[row.SHA] || row.Author != nil && row.Author.ID <= 0 || row.Committer != nil && row.Committer.ID <= 0 {
				return nil, invalidResponse(false, status)
			}
			seen[row.SHA] = true
			commit := PullCommit{SHA: row.SHA, Verified: row.Commit.Verification != nil && row.Commit.Verification.Verified}
			if row.Author != nil {
				commit.AuthorID = row.Author.ID
			}
			if row.Committer != nil {
				commit.CommitterID = row.Committer.ID
			}
			out = append(out, commit)
		}
		// A short page with a successor is not the end, even if its last
		// commit happens to be the expected head. Never credit a partial list.
		_, more, err := nextPageWithLimit(headers.Values("Link"), g.baseURL, path, int64(page), nil, 3)
		if err != nil || more && len(rows) < githubPageSize {
			return nil, invalidResponse(false, status)
		}
		if len(rows) < githubPageSize {
			break
		}
	}
	if len(out) == 0 || len(out) >= pullCommitLimit || out[len(out)-1].SHA != head {
		return nil, providerError("provider_result_capacity", "The PR commit list is incomplete or does not end at the PR head.", http.StatusOK, 0, false)
	}
	return out, nil
}
