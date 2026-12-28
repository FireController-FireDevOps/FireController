package reviewprovider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestPullCountsGraphQLPrimaryLimit(t *testing.T) {
	reset := time.Now().Add(10 * time.Minute).Truncate(time.Second).UTC()
	data := map[string]any{
		"repository": map[string]any{
			"fullDatabaseId": "42",
			"open":           map[string]int{"totalCount": 6},
			"merged":         map[string]any{"totalCount": 0, "nodes": []any{}},
		},
		"month": map[string]int{"issueCount": 0},
	}
	for i := range 12 {
		data[fmt.Sprintf("week%d", i)] = map[string]int{"issueCount": 0}
	}
	for _, tc := range []struct {
		name                             string
		resource, remaining, resetHeader string
		withData                         bool
		errs                             any
		wantRate, wantSuccess            bool
	}{
		{"errors only, proven limit", "graphql", "0", strconv.FormatInt(reset.Unix(), 10), false, []any{map[string]string{"message": "rate limit"}}, true, false},
		{"partial data, proven limit", "graphql", "0", strconv.FormatInt(reset.Unix(), 10), true, []any{map[string]string{"message": "rate limit"}}, true, false},
		{"successful final point", "graphql", "0", strconv.FormatInt(reset.Unix(), 10), true, nil, false, true},
		{"ordinary GraphQL error", "graphql", "1", strconv.FormatInt(reset.Unix(), 10), false, []any{map[string]string{"message": "ordinary error"}}, false, false},
		{"wrong quota resource", "core", "0", strconv.FormatInt(reset.Unix(), 10), false, []any{map[string]string{"message": "ordinary error"}}, false, false},
		{"unproven reset", "graphql", "0", "invalid", false, []any{map[string]string{"message": "ordinary error"}}, false, false},
		{"malformed error envelope", "graphql", "0", strconv.FormatInt(reset.Unix(), 10), false, []any{nil}, false, false},
		{"missing data without errors", "graphql", "0", strconv.FormatInt(reset.Unix(), 10), false, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-RateLimit-Resource", tc.resource)
				w.Header().Set("X-RateLimit-Remaining", tc.remaining)
				w.Header().Set("X-RateLimit-Reset", tc.resetHeader)
				response := map[string]any{}
				if tc.withData {
					response["data"] = data
				}
				if tc.errs != nil {
					response["errors"] = tc.errs
				}
				_ = json.NewEncoder(w).Encode(response)
			}))
			defer s.Close()
			g := &GitHub{baseURL: s.URL, httpClient: s.Client()}
			got, err := g.PullCounts(t.Context(), "owner/repo", reset)
			if tc.wantSuccess {
				if err != nil || got.RepositoryID != 42 || got.Open != 6 || len(got.Weeks) != 12 {
					t.Fatalf("last-point data lost: %+v, %v", got, err)
				}
				return
			}
			var failure *Error
			if !errors.As(err, &failure) || failure == nil || failure.Status != http.StatusOK {
				t.Fatalf("expected HTTP 200 provider error; got %v", err)
			}
			if tc.wantRate {
				if failure.Code != "provider_rate_limited" || !GitHubBackoffEligible(err) || failure.RetryTiming.State != "proven" ||
					!failure.RetryTiming.NotBefore.Equal(reset.Add(5*time.Second)) || failure.RetryAfterSeconds <= 0 ||
					failure.RetryableSourceRead() {
					t.Fatalf("lost proven rate-limit timing or eligibility: %+v", failure)
				}
			} else if failure.Code != "provider_invalid_response" || GitHubBackoffEligible(err) {
				t.Fatalf("ordinary invalid response changed classification: %+v", failure)
			}
			if got.RepositoryID != 0 || len(got.Weeks) != 0 {
				t.Fatalf("failed response returned data: %+v", got)
			}
		})
	}
}
