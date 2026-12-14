package reviewprovider

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// BranchHead reads one exact branch's current commit without mutation.
func (g *GitHub) BranchHead(ctx context.Context, repository, branch string) (string, error) {
	if ctx == nil || !validRepositorySelector(repository) || !validRequiredBranch(branch) {
		return "", invalidSelector()
	}
	if g == nil || g.httpClient == nil || !validBaseURL(g.baseURL) {
		return "", providerError("provider_unavailable", "The provider adapter is unavailable.", 0, 0, false)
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
	if raw.Name != branch || !validSHA(raw.Commit.SHA) || strings.ToLower(raw.Commit.SHA) != raw.Commit.SHA {
		return "", invalidResponse(false, http.StatusOK)
	}
	return raw.Commit.SHA, nil
}
