package reviewprovider

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestGitHubRequestDetailsPartitionWithoutSelectors(t *testing.T) {
	q := NewGitHubQuota()
	ctx := WithGitHubCaller(context.Background(), "lifecycle_enrichment_periodic")
	now := time.Now()
	headers := http.Header{"X-Ratelimit-Resource": []string{"core"}}
	for i := 0; i < 1000; i++ {
		p := fmt.Sprintf("/repos/private/repo/actions/runs/%d/attempts/2/jobs", i)
		q.observe(ctx, now, p, &http.Response{StatusCode: 304, Header: headers}, true, false)
	}
	q.observe(ctx, now, "/repos/private/repo/actions/runs", &http.Response{StatusCode: 403, Header: headers}, false, false)
	q.observe(ctx, now, "/repos/private/repo/actions/runs/42", nil, false, false)
	q.observe(ctx, now, "/repos/private/repo/actions/runs/42", nil, false, true)
	details := map[string]githubRequestDetail{}
	for _, row := range q.rows {
		for label, counters := range row.details {
			d := details[label]
			d.Requests += counters.Requests
			d.NotModified += counters.NotModified
			d.Forbidden += counters.Forbidden
			d.TooManyRequests += counters.TooManyRequests
			d.NoResponse += counters.NoResponse
			d.LocalSkips += counters.LocalSkips
			details[label] = d
		}
	}
	want := map[string]githubRequestDetail{
		"actions_attempt_jobs": {Requests: 1000, NotModified: 1000},
		"actions_inventory":    {Requests: 1, Forbidden: 1},
		"actions_current_run":  {Requests: 1, NoResponse: 1, LocalSkips: 1},
	}
	if len(details) != len(want) {
		t.Fatalf("detail labels: got %v, want %v", details, want)
	}
	for label, expected := range want {
		got, ok := details[label]
		if !ok || got != expected {
			t.Errorf("detail %q: got %+v (present=%t), want %+v", label, got, ok, expected)
		}
	}
}
func TestGitHubRequestDetailClassification(t *testing.T) {
	for p, w := range map[string]string{"/repos/o/r/commits/sha/check-suites": "check_suite_count", "/repos/o/r/commits/sha/check-runs": "check_inventory", "/repos/o/r/commits/sha/statuses": "status_inventory", "/repos/o/r/branches/feature%2Fname/protection": "branch_protection", "/repos/o/r/branches/feature%2Fname": "branch_tip", "/repos/o/r/rules/branches/main": "branch_rules", "/repos/o/r/git/commits/sha": "git_commit_identity", "/repos/o/r/branches/protection": "branch_tip", "/repos/o/r/branches/protection/protection": "branch_protection", "/graphql": "graphql", "/repositories/1": "repository_identity", "/user": "authenticated_identity", "/repos/o/r/pulls/2": "pull_identity", "/repos/o/r/pulls/2/reviews": "pull_reviews", "/repos/o/r/pulls/2/comments": "pull_comments", "/repos/o/r/issues/2/comments": "issue_comments", "/repositories/1/pulls/2/reviews": "pull_reviews", "/repositories/1/issues/2/comments": "issue_comments", "/unknown/private": "other"} {
		if g := githubEndpointDetail(p); g != w {
			t.Fatal(p, g, w)
		}
	}
}
