package reviewprovider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPullCounts(t *testing.T) {
	var broken atomic.Value
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Query string }
		if json.NewDecoder(r.Body).Decode(&request) != nil || strings.Contains(request.Query, "mutation") {
			t.Error("the request is not one read")
		}
		// Friday 25 December 2026 is in the week of Monday the 21st.
		for _, want := range []string{
			`merged:pullRequests(states:MERGED,first:20,orderBy:{field:CREATED_AT,direction:ASC}){totalCount nodes{mergedAt}}`,
			`month:search(type:ISSUE,query:"repo:owner/repo is:pr is:merged merged:2026-11-26..2026-12-25")`,
			`week0:search(type:ISSUE,query:"repo:owner/repo is:pr is:merged merged:2026-10-05..2026-10-11")`,
			`week11:search(type:ISSUE,query:"repo:owner/repo is:pr is:merged merged:2026-12-21..2026-12-27")`,
		} {
			if !strings.Contains(request.Query, want) {
				t.Errorf("missing %s in %s", want, request.Query)
			}
		}
		data := map[string]any{"month": map[string]int{"issueCount": 131}, "repository": map[string]any{
			"fullDatabaseId": "42", "open": map[string]int{"totalCount": 6},
			"merged": map[string]any{"totalCount": 3310, "nodes": []any{map[string]string{"mergedAt": "2025-04-12T08:00:00Z"}, map[string]string{"mergedAt": "2025-04-11T08:00:00Z"}}},
		}}
		for i := range 12 {
			data[fmt.Sprintf("week%d", i)] = map[string]int{"issueCount": i}
		}
		repo := data["repository"].(map[string]any)
		switch broken.Load() {
		case "missing week":
			delete(data, "week3")
		case "null week":
			data["week3"] = nil
		case "empty week":
			data["week3"] = map[string]int{}
		case "empty month":
			data["month"] = map[string]int{}
		case "missing open":
			delete(repo, "open")
		case "missing merged":
			delete(repo, "merged")
		case "open total":
			repo["open"] = map[string]int{}
		case "merged total":
			delete(repo["merged"].(map[string]any), "totalCount")
		case "missing nodes":
			delete(repo["merged"].(map[string]any), "nodes")
		case "null nodes":
			repo["merged"].(map[string]any)["nodes"] = nil
		case "empty positive nodes":
			repo["merged"].(map[string]any)["nodes"] = []any{}
		case "missing zero nodes":
			repo["merged"] = map[string]any{"totalCount": 0}
		case "zero with nodes":
			repo["merged"].(map[string]any)["totalCount"] = 0
		case "fewer merges than nodes":
			repo["merged"].(map[string]any)["totalCount"] = 1
		case "null sample node":
			repo["merged"] = map[string]any{"totalCount": 1, "nodes": []any{nil}}
		case "malformed sample node":
			repo["merged"] = map[string]any{"totalCount": 1, "nodes": []any{map[string]string{"mergedAt": "not-a-date"}}}
		case "complete sample":
			repo["merged"].(map[string]any)["totalCount"] = 2
		case "full bounded partial sample":
			// A later-created 21st PR can merge before all 20 returned PRs.
			nodes := make([]any, 20)
			for i := range nodes {
				nodes[i] = map[string]string{"mergedAt": "2025-04-12T08:00:00Z"}
			}
			repo["merged"] = map[string]any{"totalCount": 21, "nodes": nodes}
		case "zeros":
			repo["open"] = map[string]int{"totalCount": 0}
			repo["merged"] = map[string]any{"totalCount": 0, "nodes": []any{}}
			data["month"] = map[string]int{"issueCount": 0}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer s.Close()
	g := &GitHub{baseURL: s.URL, httpClient: s.Client()}
	now := time.Date(2026, 12, 25, 19, 0, 0, 0, time.FixedZone("NZDT", 13*3600))
	got, err := g.PullCounts(t.Context(), "owner/repo", now)
	if err != nil {
		t.Fatal(err)
	}
	if got.RepositoryID != 42 || got.Open != 6 || got.Merged != 3310 || got.Month != 131 || !got.FirstMergeAt.IsZero() ||
		len(got.Weeks) != 12 || got.Weeks[11].Merged != 11 || got.Weeks[11].Monday.Format(time.DateOnly) != "2026-12-21" {
		t.Errorf("counts %+v", got)
	}
	broken.Store("complete sample")
	if got, err := g.PullCounts(t.Context(), "owner/repo", now); err != nil || got.Merged != 2 || !got.FirstMergeAt.Equal(time.Date(2025, 4, 11, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("complete sample must establish first merge: %+v, %v", got, err)
	}
	broken.Store("full bounded partial sample")
	if got, err := g.PullCounts(t.Context(), "owner/repo", now); err != nil || got.Merged != 21 || !got.FirstMergeAt.IsZero() {
		t.Errorf("bounded partial sample cannot establish first merge: %+v, %v", got, err)
	}
	for _, name := range []string{"missing week", "null week", "empty week", "empty month", "missing open", "missing merged", "open total", "merged total", "missing nodes", "null nodes", "empty positive nodes", "missing zero nodes", "zero with nodes", "fewer merges than nodes", "null sample node", "malformed sample node"} {
		broken.Store(name)
		if _, err := g.PullCounts(t.Context(), "owner/repo", now); err == nil {
			t.Fatal(name, "was counted as none")
		}
	}
	broken.Store("zeros")
	if got, err := g.PullCounts(t.Context(), "owner/repo", now); err != nil || got.Open != 0 || got.Merged != 0 || got.Month != 0 || !got.FirstMergeAt.IsZero() {
		t.Fatal("explicit zeros", got, err)
	}
	if _, err := g.PullCounts(t.Context(), `owner/repo" is:open`, now); err == nil {
		t.Fatal("the search accepted a second term")
	}
}
