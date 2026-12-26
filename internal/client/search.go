package client

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// SearchOptions selects matches in the bound project. Without a kind the
// answer holds the best few of each kind and has no further pages.
type SearchOptions struct {
	Query  string `json:"query"`
	Kind   string `json:"kind,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type SearchCounts struct {
	Job     int64 `json:"job"`
	Note    int64 `json:"note"`
	Finding int64 `json:"finding"`
}

// SearchItem is one matching job, note or finding. A finding is identified by
// its run ID and source finding ID; an import can change its position, Finding.
type SearchItem struct {
	Kind            string `json:"kind"`
	ID              string `json:"id"`
	Finding         *int64 `json:"finding,omitempty"`
	SourceFindingID string `json:"source_finding_id,omitempty"`
	Title           string `json:"title"`
	Snippet         string `json:"snippet"`
	Field           string `json:"field"`
	Status          string `json:"status"`
	Severity        string `json:"severity,omitempty"`
	PullNumber      int64  `json:"pull_number,omitempty"`
	Channel         string `json:"channel,omitempty"`
	JobID           string `json:"job_id,omitempty"`
	WorkerID        string `json:"worker_id,omitempty"`
	At              string `json:"at"`
}

type SearchResults struct {
	ProjectID string       `json:"project_id"`
	Query     string       `json:"query"`
	Kind      string       `json:"kind,omitempty"`
	Counts    SearchCounts `json:"counts"`
	Items     []SearchItem `json:"items"`
	Cursor    string       `json:"cursor,omitempty"`
	HasMore   bool         `json:"has_more"`
	Indexing  bool         `json:"indexing,omitempty"`
}

var searchKinds = []string{"job", "note", "finding"}

func ValidateSearchOptions(o SearchOptions) error {
	if strings.TrimSpace(o.Query) == "" || len(o.Query) > 200 || !utf8.ValidString(o.Query) ||
		o.Kind != "" && !slices.Contains(searchKinds, o.Kind) || o.Limit < 0 || o.Limit > 100 ||
		len(o.Cursor) > 4096 || o.Cursor != "" && (o.Kind == "" || !utf8.ValidString(o.Cursor) || strings.TrimSpace(o.Cursor) != o.Cursor) {
		return validation()
	}
	return nil
}

// Search finds jobs, notes and review findings by their words. It is a plain
// text search: no provider or model is asked, and nothing changes.
func (c *Client) Search(ctx context.Context, options SearchOptions) (SearchResults, error) {
	if ValidateSearchOptions(options) != nil {
		return SearchResults{}, validation()
	}
	query := url.Values{"q": {options.Query}}
	if options.Kind != "" {
		query.Set("kind", options.Kind)
	}
	if options.Limit != 0 {
		query.Set("limit", strconv.Itoa(options.Limit))
	}
	if options.Cursor != "" {
		query.Set("cursor", options.Cursor)
	}
	var result SearchResults
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("search"), query, true, "", nil, http.StatusOK, false, &result, 2<<20, decodeReviewResponse); err != nil {
		return SearchResults{}, err
	}
	limit := options.Limit
	if limit == 0 {
		limit = 20
		if options.Kind == "" {
			limit = 5
		}
	}
	maxItems := limit
	if options.Kind == "" {
		maxItems *= len(searchKinds)
	}
	if result.ProjectID != c.identity.ProjectID || result.Query != options.Query || result.Kind != options.Kind || result.Items == nil || result.HasMore != (result.Cursor != "") || len(result.Items) > maxItems || (options.Kind == "" && result.HasMore) || len(result.Cursor) > 4096 || strings.TrimSpace(result.Cursor) != result.Cursor || result.Counts.Job < 0 || result.Counts.Note < 0 || result.Counts.Finding < 0 {
		return SearchResults{}, invalidResponse()
	}
	counts := map[string]int64{"job": result.Counts.Job, "note": result.Counts.Note, "finding": result.Counts.Finding}
	seen := map[string]int64{}
	for _, item := range result.Items {
		if !slices.Contains(searchKinds, item.Kind) || !validID(item.ID) || options.Kind != "" && item.Kind != options.Kind || (item.Kind == "finding") != (item.Finding != nil) || (item.Kind == "finding") != (item.SourceFindingID != "") || len(item.SourceFindingID) > 256 || (!validTimestamp(item.At) && !(item.Kind == "finding" && item.At == "")) || item.Finding != nil && (*item.Finding < 0 || !validPullNumber(item.PullNumber) || !validReviewRunID(item.ID)) {
			return SearchResults{}, invalidResponse()
		}
		seen[item.Kind]++
		if seen[item.Kind] > int64(limit) || seen[item.Kind] > counts[item.Kind] {
			return SearchResults{}, invalidResponse()
		}
	}
	return result, nil
}
