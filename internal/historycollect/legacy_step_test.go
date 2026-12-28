package historycollect

import (
	"context"
	"encoding/json"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// Provider exposes reads only. Each Page call returns one bounded provider GET;
// it cannot follow arbitrary URLs or post reviews/checkpoints.
type Provider interface {
	Repository(context.Context, int64) (reviewprovider.Repository, error)
	Pull(context.Context, string, int64) (reviewprovider.Pull, error)
	ReviewsPageByRepositoryID(context.Context, int64, int64, int64) (reviewprovider.Page[reviewprovider.HostedReview], error)
	ReviewCommentsPageByRepositoryID(context.Context, int64, int64, int64) (reviewprovider.Page[reviewprovider.ReviewComment], error)
	IssueCommentsPageByRepositoryID(context.Context, int64, int64, int64) (reviewprovider.Page[reviewprovider.IssueComment], error)
}

// Step performs provider work without a storage dependency. Its owner persists
// the capture and Next atomically before acknowledging progress. These facts
// have no import, source-finalization or native-coverage side effect.
func Step(ctx context.Context, provider Provider, repositoryID int64, selection Selection, position Position) (Capture, error) {
	s, err := Normalize(selection)
	if err != nil || ctx == nil || provider == nil || !validRepositoryID(repositoryID) || !validPosition(s, position) {
		return Capture{}, invalid()
	}
	if err := ctx.Err(); err != nil {
		return Capture{}, err
	}
	ctx = reviewprovider.WithGitHubCaller(ctx, "history_import")
	repository, err := provider.Repository(ctx, repositoryID)
	if err != nil {
		return Capture{}, err
	}
	if repository.ID != repositoryID || repository.FullName == "" {
		return Capture{}, core.Fail("collection_source_changed", "The selected repository identity changed.", 409)
	}
	if err := ctx.Err(); err != nil {
		return Capture{}, err
	}
	number := s.PullNumbers[position.PullIndex]
	var facts any
	var count int
	var nextPage int64
	switch position.Resource {
	case "pull":
		var pull reviewprovider.Pull
		pull, err = provider.Pull(ctx, repository.FullName, number)
		if err == nil && (pull.RepositoryID != repositoryID || pull.Number != number) {
			return Capture{}, core.Fail("collection_source_changed", "The selected PR identity changed.", 409)
		}
		facts, count = pull, 1
	case "reviews":
		var page reviewprovider.Page[reviewprovider.HostedReview]
		page, err = provider.ReviewsPageByRepositoryID(ctx, repositoryID, number, position.Page)
		facts, count, nextPage = page.Items, len(page.Items), page.NextPage
	case "review_comments":
		var page reviewprovider.Page[reviewprovider.ReviewComment]
		page, err = provider.ReviewCommentsPageByRepositoryID(ctx, repositoryID, number, position.Page)
		facts, count, nextPage = page.Items, len(page.Items), page.NextPage
	case "issue_comments":
		var page reviewprovider.Page[reviewprovider.IssueComment]
		page, err = provider.IssueCommentsPageByRepositoryID(ctx, repositoryID, number, position.Page)
		facts, count, nextPage = page.Items, len(page.Items), page.NextPage
	}
	if err != nil {
		return Capture{}, err
	}
	if err := ctx.Err(); err != nil {
		return Capture{}, err
	}
	if nextPage != 0 && (position.Resource == "pull" || position.Page == maxPage || nextPage != position.Page+1) {
		return Capture{}, core.Fail("collection_source_invalid", "The provider collection continuation is invalid.", 502)
	}
	body, err := json.Marshal(facts)
	if err != nil || len(body) > 8<<20 || count > 100 || (position.Resource != "pull" && string(body) == "null") {
		return Capture{}, core.Fail("collection_source_invalid", "The provider collection page is invalid or too large.", 502)
	}
	next := position
	if nextPage != 0 {
		next.Page = nextPage
	} else {
		next.Page = 1
		switch position.Resource {
		case "pull":
			next.Resource = "reviews"
		case "reviews":
			next.Resource = "review_comments"
		case "review_comments":
			next.Resource = "issue_comments"
		case "issue_comments":
			next.PullIndex++
			next.Resource = "pull"
		}
	}
	result := Capture{Version: 1, RepositoryID: repositoryID, RepositoryName: repository.FullName, PullNumber: number, Resource: position.Resource, Page: position.Page, CollectedAt: time.Now().UTC().Format(time.RFC3339Nano), Count: count, Facts: body}
	if next.PullIndex < len(s.PullNumbers) {
		result.Next = &next
	}
	return result, nil
}
