package reviewprovider

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// BranchRepository resolves the live repository selected by the same name
// used for a watched branch's reads, independently of Actions run metadata.
func (g *GitHub) BranchRepository(ctx context.Context, repository string) (Repository, error) {
	if ctx == nil || !validRepositorySelector(repository) {
		return Repository{}, invalidSelector()
	}
	if g == nil || g.httpClient == nil || !validBaseURL(g.baseURL) {
		return Repository{}, providerError("provider_unavailable", "The provider adapter is unavailable.", 0, 0, false)
	}
	data, headers, status, err := g.requestBytesWithConditional(ctx, http.MethodGet, "/repos/"+repository, nil, nil, false)
	if err != nil {
		return Repository{}, err
	}
	if status != http.StatusOK {
		return Repository{}, statusError(&http.Response{StatusCode: status, Header: headers}, false)
	}
	var raw githubRepository
	if decodeProviderJSON(data, &raw) != nil {
		return Repository{}, invalidResponse(false, status)
	}
	resolved, err := normalizeRepository(raw, 0)
	if err != nil || !strings.EqualFold(resolved.FullName, repository) {
		return Repository{}, invalidResponse(false, http.StatusOK)
	}
	if err := ctx.Err(); err != nil {
		return Repository{}, providerTransportError(ctx, err, false)
	}
	return resolved, nil
}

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
	if err := ctx.Err(); err != nil {
		return "", providerTransportError(ctx, err, false)
	}
	return raw.Commit.SHA, nil
}
