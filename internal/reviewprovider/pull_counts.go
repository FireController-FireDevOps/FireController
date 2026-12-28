package reviewprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// PullCounts says how many pull requests a repository has open and merged.
type PullCounts struct {
	RepositoryID        int64
	Open, Merged, Month int
	// FirstMergeAt is known only when all merged pull requests fit in the
	// bounded sample. It is zero for an empty or incomplete sample.
	FirstMergeAt time.Time
	Weeks        []PullCountWeek
}

// PullCountWeek counts the merges of one week from Monday, in UTC.
type PullCountWeek struct {
	Monday time.Time
	Merged int
}

const pullCountWeeks = 12

type githubPullCounts struct {
	Data   map[string]json.RawMessage `json:"data"`
	Errors []json.RawMessage          `json:"errors"`
}
type githubPullCountRepository struct {
	ID   string `json:"fullDatabaseId"`
	Open struct {
		Total int `json:"totalCount,required"`
	} `json:"open,required"`
	Merged struct {
		Total int `json:"totalCount,required"`
		Nodes []struct {
			MergedAt string `json:"mergedAt"`
		} `json:"nodes,required"`
	} `json:"merged,required"`
}

// PullCounts counts a repository's pull requests in one request.
func (g *GitHub) PullCounts(ctx context.Context, repository string, now time.Time) (PullCounts, error) {
	if ctx == nil || !validRepositorySelector(repository) {
		return PullCounts{}, invalidSelector()
	}
	if g == nil || g.httpClient == nil || !validBaseURL(g.baseURL) {
		return PullCounts{}, providerError("provider_unavailable", "The provider adapter is unavailable.", 0, 0, false)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monday := today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
	var query strings.Builder
	// GitHub can't sort pull requests by merge time. Keep this one bounded
	// request and report a first merge only when the sample is complete.
	query.WriteString(`query($owner:String!,$name:String!){repository(owner:$owner,name:$name){fullDatabaseId open:pullRequests(states:OPEN){totalCount} merged:pullRequests(states:MERGED,first:20,orderBy:{field:CREATED_AT,direction:ASC}){totalCount nodes{mergedAt}}}`)
	count := func(alias string, from, to time.Time) {
		fmt.Fprintf(&query, ` %s:search(type:ISSUE,query:"repo:%s is:pr is:merged merged:%s..%s"){issueCount}`, alias, repository, from.Format(time.DateOnly), to.Format(time.DateOnly))
	}
	count("month", today.AddDate(0, 0, -29), today)
	out := PullCounts{Weeks: make([]PullCountWeek, pullCountWeeks)}
	for i := range out.Weeks {
		out.Weeks[i].Monday = monday.AddDate(0, 0, 7*(i-pullCountWeeks+1))
		count("week"+strconv.Itoa(i), out.Weeks[i].Monday, out.Weeks[i].Monday.AddDate(0, 0, 6))
	}
	query.WriteString("}")
	owner, name, _ := strings.Cut(repository, "/")
	body, _ := json.Marshal(map[string]any{"query": query.String(), "variables": map[string]string{"owner": owner, "name": name}})
	data, headers, status, err := g.pullReviewPage(ctx, body)
	if err != nil {
		return PullCounts{}, err
	}
	if status != http.StatusOK {
		return PullCounts{}, statusError(&http.Response{StatusCode: status, Header: headers}, false)
	}
	var response githubPullCounts
	var repo githubPullCountRepository
	if json.Unmarshal(data, &response) != nil {
		return PullCounts{}, invalidResponse(false, status)
	}
	if len(response.Errors) != 0 {
		for _, entry := range response.Errors {
			if _, ok := jsonObject(entry); !ok {
				return PullCounts{}, invalidResponse(false, status)
			}
		}
		// Only an error envelope can turn exhausted quota into a refusal.
		// Successful last-point data must remain valid.
		if failure := ciSuiteBatchPrimaryLimit(headers); failure != nil {
			return PullCounts{}, failure
		}
		return PullCounts{}, invalidResponse(false, status)
	}
	if decodeProviderJSON(response.Data["repository"], &repo) != nil {
		return PullCounts{}, invalidResponse(false, status)
	}
	out.RepositoryID, err = strconv.ParseInt(repo.ID, 10, 64)
	if err != nil || out.RepositoryID <= 0 || repo.Open.Total < 0 || repo.Merged.Total < 0 {
		return PullCounts{}, invalidResponse(false, status)
	}
	// A positive merged count must supply its merge-time sample. A
	// missing or contradictory sample is an invalid provider response.
	if len(repo.Merged.Nodes) > repo.Merged.Total || (repo.Merged.Total > 0 && len(repo.Merged.Nodes) == 0) {
		return PullCounts{}, invalidResponse(false, status)
	}
	out.Open, out.Merged = repo.Open.Total, repo.Merged.Total
	for _, node := range repo.Merged.Nodes {
		at, err := time.Parse(time.RFC3339, node.MergedAt)
		if err != nil {
			return PullCounts{}, invalidResponse(false, status)
		}
		if len(repo.Merged.Nodes) == repo.Merged.Total && (out.FirstMergeAt.IsZero() || at.Before(out.FirstMergeAt)) {
			out.FirstMergeAt = at.UTC()
		}
	}
	read := func(alias string, into *int) {
		var found *struct {
			Count int `json:"issueCount,required"`
		}
		if decodeProviderJSON(response.Data[alias], &found) != nil || found == nil || found.Count < 0 {
			err = invalidResponse(false, status)
			return
		}
		*into = found.Count
	}
	read("month", &out.Month)
	for i := range out.Weeks {
		read("week"+strconv.Itoa(i), &out.Weeks[i].Merged)
	}
	if err != nil {
		return PullCounts{}, err
	}
	return out, nil
}
