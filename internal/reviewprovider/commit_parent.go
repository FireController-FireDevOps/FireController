package reviewprovider

import (
	"context"
	"strings"
)

// FirstParent reads one commit's first parent, or "" for a root commit.
func (g *GitHub) FirstParent(ctx context.Context, repository, sha string) (string, error) {
	if !validRepositorySelector(repository) || !validSHA(sha) {
		return "", invalidSelector()
	}
	var raw struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents,required"`
	}
	if err := g.getJSON(ctx, "/repos/"+repository+"/git/commits/"+sha, nil, &raw); err != nil {
		return "", err
	}
	if !validSHA(raw.SHA) || !strings.EqualFold(raw.SHA, sha) {
		return "", invalidResponse(false, 200)
	}
	if len(raw.Parents) == 0 {
		return "", nil
	}
	if !validSHA(raw.Parents[0].SHA) {
		return "", invalidResponse(false, 200)
	}
	return raw.Parents[0].SHA, nil
}
