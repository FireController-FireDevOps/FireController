package client

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestReviewSchedulingConflictGuidanceNamesResource(t *testing.T) {
	const prefix = "/api/v1/projects/project_fixture/reviews/"
	const key = "original-review-change"
	for _, tc := range []struct {
		name, path, body, guidance string
		call                       func(*Client) error
	}{
		{"queue priority", "queue-priority", `{"expected_revision":3,"pull_numbers":[42],"priority":true}`, "Read current queue priority with reviews queue-priority / review_queue_priority_read.", func(c *Client) error {
			_, err := c.SetReviewQueuePriority(t.Context(), key, ReviewQueuePriorityChange{ExpectedRevision: 3, PullNumbers: []int64{42}, Priority: true})
			return err
		}},
		{"scheduling", "pulls/42/scheduling", `{"expected_revision":3,"paused":true}`, "Read current scheduling with reviews scheduling read --pr 42 / review_pull_scheduling_read.", func(c *Client) error {
			_, err := c.ConfigureReviewPullScheduling(t.Context(), key, 42, ConfigureReviewPullSchedulingRequest{ExpectedRevision: 3, Paused: true})
			return err
		}},
	} {
		for _, status := range []int{http.StatusConflict, http.StatusInternalServerError} {
			t.Run(tc.name+"/"+http.StatusText(status), func(t *testing.T) {
				c := &Client{base: &url.URL{Scheme: "https", Host: "synthetic.invalid"}, token: "inert-transport-marker", identity: profile.Context{ProjectID: "project_fixture"}}
				calls := 0
				c.http = &http.Client{Transport: identityBootstrapTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					body, err := io.ReadAll(r.Body)
					if err != nil || r.Method != http.MethodPost || r.URL.Path != prefix+tc.path || r.Header.Get("Idempotency-Key") != key || string(body) != tc.body {
						t.Error("mutation request changed its original identity", err)
					}
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"review_conflict","message":"Revision changed.","details":{"current_revision":4}},"request_id":"refusal-fixture"}`))}, nil
				})}
				err := tc.call(c)
				var failure *Error
				if !errors.As(err, &failure) || failure.Code != "review_conflict" || failure.Status != status || failure.RequestID != "refusal-fixture" || calls != 1 {
					t.Fatal("refusal lost its original facts or was retried", err, calls)
				}
				if status == http.StatusConflict {
					if failure.OutcomeUnknown || !strings.HasPrefix(failure.Action, tc.guidance) || !strings.Contains(failure.Action, "current revision and a new idempotency key") {
						t.Fatalf("stale explanation = %q", failure.Action)
					}
				} else if !failure.OutcomeUnknown || !strings.Contains(failure.Action, "same idempotency key") || strings.Contains(failure.Action, "new idempotency key") {
					t.Fatalf("unknown outcome lost original recovery guidance: %q", failure.Action)
				}
			})
		}
	}
}
