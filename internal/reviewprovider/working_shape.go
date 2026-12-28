package reviewprovider

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

// WorkingShape is what a repository shows about how its work reaches the
// main branch.
type WorkingShape struct {
	MainBranch string
	// DevelopBranch is a develop branch with work main doesn't have yet.
	DevelopBranch string
	// StackedPulls says an open PR is based on another open PR's branch.
	StackedPulls bool
	// AllPulls says every open PR was looked at.
	AllPulls bool
}

var developBranches = []string{"develop", "dev", "development"}

// ReadWorkingShape reads a repository's branches and one page of open PRs.
func (g *GitHub) ReadWorkingShape(ctx context.Context, repositoryID int64) (WorkingShape, error) {
	if repositoryID <= 0 {
		return WorkingShape{}, invalidSelector()
	}
	var repository struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := g.getJSON(ctx, "/repositories/"+strconv.FormatInt(repositoryID, 10), nil, &repository); err != nil {
		return WorkingShape{}, err
	}
	if !validRepositorySelector(repository.FullName) || !validRequiredBranch(repository.DefaultBranch) {
		return WorkingShape{}, invalidResponse(false, http.StatusOK)
	}
	shape := WorkingShape{MainBranch: repository.DefaultBranch}
	var mainHead string
	for _, branch := range developBranches {
		if branch == shape.MainBranch {
			continue
		}
		// The comparison endpoint also accepts tags. Resolve branch names in the
		// branch namespace and compare their exact observed commit IDs instead.
		developHead, err := g.BranchHead(ctx, repository.FullName, branch)
		var failure *Error
		if errors.As(err, &failure) && failure.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return WorkingShape{}, err
		}
		if mainHead == "" {
			mainHead, err = g.BranchHead(ctx, repository.FullName, shape.MainBranch)
			if err != nil {
				return WorkingShape{}, err
			}
		}
		var compared struct {
			AheadBy int64 `json:"ahead_by,required"`
		}
		// Only the first page of a comparison lists its files.
		query := url.Values{"per_page": {"1"}, "page": {"2"}}
		err = g.getJSON(ctx, "/repos/"+repository.FullName+"/compare/"+mainHead+"..."+developHead, query, &compared)
		if errors.As(err, &failure) && failure.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return WorkingShape{}, err
		}
		if compared.AheadBy < 0 {
			return WorkingShape{}, invalidResponse(false, http.StatusOK)
		}
		if compared.AheadBy > 0 {
			shape.DevelopBranch = branch
			break
		}
	}
	body, headers, status, err := g.requestBytes(ctx, http.MethodGet, "/repos/"+repository.FullName+"/pulls", url.Values{"state": {"open"}, "per_page": {"100"}, "page": {"1"}}, nil)
	if err != nil {
		return WorkingShape{}, err
	}
	if status != http.StatusOK {
		return WorkingShape{}, statusError(&http.Response{StatusCode: status, Header: headers}, false)
	}
	var pulls []struct {
		Head struct {
			Ref  string `json:"ref,required"`
			Repo *struct {
				ID int64 `json:"id,required"`
			} `json:"repo,required"`
		} `json:"head,required"`
		Base struct {
			Ref string `json:"ref,required"`
		} `json:"base,required"`
	}
	if decodeProviderJSON(body, &pulls) != nil || pulls == nil {
		return WorkingShape{}, invalidResponse(false, status)
	}
	heads := map[string]bool{}
	for _, pull := range pulls {
		if !validRequiredBranch(pull.Head.Ref) || !validRequiredBranch(pull.Base.Ref) ||
			pull.Head.Repo != nil && pull.Head.Repo.ID <= 0 {
			return WorkingShape{}, invalidResponse(false, status)
		}
		// The main and develop branches can be a PR's head without a stack.
		if pull.Head.Repo != nil && pull.Head.Repo.ID == repositoryID && pull.Head.Ref != shape.MainBranch && pull.Head.Ref != shape.DevelopBranch {
			heads[pull.Head.Ref] = true
		}
	}
	for _, pull := range pulls {
		shape.StackedPulls = shape.StackedPulls || heads[pull.Base.Ref]
	}
	shape.AllPulls = true
	for _, header := range headers.Values("Link") {
		links, err := parseLinkHeader(header)
		if err != nil {
			return WorkingShape{}, invalidResponse(false, status)
		}
		for _, link := range links {
			if link.next {
				shape.AllPulls = false
			}
		}
	}
	return shape, nil
}
