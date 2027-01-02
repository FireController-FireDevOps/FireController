package reviewprovider

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// These two reads serve the branch health monitor only. They go when the
// monitor moves to the run-attempt reader.

// BranchRepository resolves the live repository selected by the same name
// used for a watched branch's reads, independently of Actions run metadata.
func (g *GitHub) BranchRepository(ctx context.Context, repository string) (Repository, error) {
	if ctx == nil || !validRepositorySelector(repository) {
		return Repository{}, invalidSelector()
	}
	if g == nil || g.httpClient == nil || !validBaseURL(g.baseURL) {
		return Repository{}, providerError("provider_unavailable", "The provider adapter is unavailable.", 0, 0, false)
	}
	var raw githubRepository
	if err := g.getJSON(ctx, "/repos/"+repository, nil, &raw); err != nil {
		return Repository{}, err
	}
	resolved, err := normalizeRepository(raw, 0)
	if err != nil || !strings.EqualFold(resolved.FullName, repository) {
		return Repository{}, invalidResponse(false, http.StatusOK)
	}
	if ctx.Err() != nil {
		return Repository{}, providerTransportError(ctx, ctx.Err(), false)
	}
	return resolved, nil
}

// CIStatuses reads the bounded exact-head status inventory without supplying
// any check-run or workflow evidence.
func (g *GitHub) CIStatuses(ctx context.Context, repository, head string) (CIResultInventory, error) {
	if ctx == nil || !validRepositorySelector(repository) || !validSHA(head) || strings.ToLower(head) != head {
		return CIResultInventory{}, invalidSelector()
	}
	if g == nil || g.httpClient == nil || !validBaseURL(g.baseURL) {
		return CIResultInventory{}, providerError("provider_unavailable", "The provider adapter is unavailable.", 0, 0, false)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Branch-health callers need only status facts, not required-check
	// App attribution. Preserve the existing endpoint and permission scope.
	statuses, err := g.collectCIStatuses(ctx, "/repos/"+repository+"/commits/"+head+"/statuses", &actionsBudget{}, false)
	if err != nil {
		return CIResultInventory{}, err
	}
	if ctx.Err() != nil {
		return CIResultInventory{}, providerError("provider_unavailable", "The provider request was canceled.", 0, 0, false)
	}
	return CIResultInventory{Repository: repository, HeadSHA: head, ObservedAt: time.Now().UTC(), Statuses: statuses}, nil
}
