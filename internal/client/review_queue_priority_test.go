package client

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestReviewQueuePriorityInvalidResponse(t *testing.T) {
	const key = "priority-original"
	const project = "project_fixture"
	const target = "/api/v1/projects/" + project + "/reviews/queue-priority"
	change := ReviewQueuePriorityChange{ExpectedRevision: 0, PullNumbers: []int64{1}, Priority: true}
	want := ReviewQueuePriority{ProjectID: project, Revision: 1, PriorityPulls: []int64{1}}
	tooMany := make([]int64, 101)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	oversized, err := json.Marshal(ReviewQueuePriority{ProjectID: project, Revision: 1, PriorityPulls: tooMany})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body string }{
		{"wrong project", `{"project_id":"project_other","revision":1,"priority_pulls":[1]}`},
		{"negative revision", `{"project_id":"project_fixture","revision":-1,"priority_pulls":[1]}`},
		{"unconfigured with pulls", `{"project_id":"project_fixture","revision":0,"priority_pulls":[1]}`},
		{"zero pull", `{"project_id":"project_fixture","revision":1,"priority_pulls":[0]}`},
		{"negative pull", `{"project_id":"project_fixture","revision":1,"priority_pulls":[-1]}`},
		{"out of range pull", `{"project_id":"project_fixture","revision":1,"priority_pulls":[2147483648]}`},
		{"duplicate pull", `{"project_id":"project_fixture","revision":1,"priority_pulls":[1,1]}`},
		{"unordered pulls", `{"project_id":"project_fixture","revision":1,"priority_pulls":[2,1]}`},
		{"oversized list", string(oversized)},
		{"null list", `{"project_id":"project_fixture","revision":1,"priority_pulls":null}`},
		{"missing list", `{"project_id":"project_fixture","revision":1}`},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				c := &Client{base: &url.URL{Scheme: "https", Host: "synthetic.invalid"}, token: "inert-transport-marker", identity: profile.Context{ProjectID: project}}
				calls := 0
				var originalBody string
				c.http = &http.Client{Transport: identityBootstrapTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					if r.Method != method || r.URL.Path != target {
						t.Error("priority request changed its original target or method")
					}
					if method == http.MethodPost {
						raw, err := io.ReadAll(r.Body)
						if err != nil || r.Header.Get("Idempotency-Key") != key {
							t.Error("priority mutation changed its original key or body", err)
						}
						var got ReviewQueuePriorityChange
						if json.Unmarshal(raw, &got) != nil || !reflect.DeepEqual(got, change) {
							t.Error("priority mutation changed its original change")
						}
						if calls == 1 {
							originalBody = string(raw)
						} else if string(raw) != originalBody {
							t.Error("priority recovery changed the original wire request")
						}
					} else if r.Header.Get("Idempotency-Key") != "" {
						t.Error("read unexpectedly sent a mutation key")
					}
					body := tc.body
					if calls > 1 {
						wire, err := json.Marshal(want)
						if err != nil {
							return nil, err
						}
						body = string(wire)
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
				})}

				var out ReviewQueuePriority
				var err error
				if method == http.MethodGet {
					out, err = c.ReadReviewQueuePriority(t.Context())
				} else {
					out, err = c.SetReviewQueuePriority(t.Context(), key, change)
				}
				var failure *Error
				if !errors.As(err, &failure) || failure.Code != "invalid_response" || calls != 1 || failure.OutcomeUnknown != (method == http.MethodPost) || !reflect.DeepEqual(out, ReviewQueuePriority{}) {
					t.Fatal("invalid priority response was returned or retried", out, err, calls)
				}
				if method == http.MethodPost {
					for _, part := range []string{"exact same idempotency key", "request body", "selected binding"} {
						if !strings.Contains(failure.Action, part) {
							t.Fatal("mutation lost original request recovery guidance", failure)
						}
					}
					out, err = c.SetReviewQueuePriority(t.Context(), key, change)
					if err != nil || calls != 2 || !reflect.DeepEqual(out, want) {
						t.Fatal("explicit same-key recovery failed", out, err, calls)
					}
				}
			})
		}
	}
}

func TestReviewQueuePriorityValidResponses(t *testing.T) {
	const project = "project_fixture"
	for _, want := range []ReviewQueuePriority{
		{ProjectID: project, Revision: 0, PriorityPulls: []int64{}},
		{ProjectID: project, Revision: 5, PriorityPulls: []int64{}},
		{ProjectID: project, Revision: 5, PriorityPulls: []int64{1, 2147483647}},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			wire, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			c := &Client{base: &url.URL{Scheme: "https", Host: "synthetic.invalid"}, token: "inert-transport-marker", identity: profile.Context{ProjectID: project}}
			calls := 0
			c.http = &http.Client{Transport: identityBootstrapTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(wire)))}, nil
			})}
			var out ReviewQueuePriority
			if method == http.MethodGet {
				out, err = c.ReadReviewQueuePriority(t.Context())
			} else {
				out, err = c.SetReviewQueuePriority(t.Context(), "priority-original", ReviewQueuePriorityChange{ExpectedRevision: want.Revision, PullNumbers: []int64{2}, Priority: false})
			}
			if err != nil || calls != 1 || !reflect.DeepEqual(out, want) {
				t.Fatal("valid priority response rejected or retried", method, want, out, err, calls)
			}
		}
	}
}
