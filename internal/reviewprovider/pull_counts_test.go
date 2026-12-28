package reviewprovider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPullCounts(t *testing.T) {
	broken := ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Query string }
		if json.NewDecoder(r.Body).Decode(&request) != nil || strings.Contains(request.Query, "mutation") {
			t.Error("the request is not one read")
		}
		// Friday 25 December 2026 is in the week of Monday the 21st.
		for _, want := range []string{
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
		delete(data, broken)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer s.Close()
	g := &GitHub{baseURL: s.URL, httpClient: s.Client()}
	now := time.Date(2026, 12, 25, 19, 0, 0, 0, time.FixedZone("NZDT", 13*3600))
	got, err := g.PullCounts(t.Context(), "owner/repo", now)
	if err != nil {
		t.Fatal(err)
	}
	if got.RepositoryID != 42 || got.Open != 6 || got.Merged != 3310 || got.Month != 131 || !got.FirstMergeAt.Equal(time.Date(2025, 4, 11, 8, 0, 0, 0, time.UTC)) ||
		len(got.Weeks) != 12 || got.Weeks[11].Merged != 11 || got.Weeks[11].Monday.Format(time.DateOnly) != "2026-12-21" {
		t.Fatalf("counts %+v", got)
	}
	broken = "week3"
	if _, err := g.PullCounts(t.Context(), "owner/repo", now); err == nil {
		t.Fatal("a missing week was counted as none")
	}
	if _, err := g.PullCounts(t.Context(), `owner/repo" is:open`, now); err == nil {
		t.Fatal("the search accepted a second term")
	}
}
