package reviewprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestMetadataQualificationDispatchBudgetBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                                                       string
		parentTimeout, lifetimeTimeout, cancelAfter, responseDelay time.Duration
		cancelLifetime                                             bool
		wantElapsed                                                time.Duration
		wantCalls                                                  int64
	}{
		{name: "parent deadline", parentTimeout: time.Second, responseDelay: 5 * time.Second, wantElapsed: time.Second, wantCalls: 1},
		{name: "aggregate deadline", responseDelay: 4 * time.Second, wantElapsed: 15 * time.Second, wantCalls: 4},
		{name: "parent cancellation", cancelAfter: time.Second, responseDelay: 5 * time.Second, wantElapsed: time.Second, wantCalls: 1},
		{name: "dispatch lifetime cancellation", cancelAfter: time.Second, cancelLifetime: true, responseDelay: 5 * time.Second, wantElapsed: time.Second, wantCalls: 1},
		{name: "dispatch lifetime deadline", lifetimeTimeout: time.Second, responseDelay: 5 * time.Second, wantElapsed: time.Second, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent, cancelParent := context.WithCancel(t.Context())
				defer cancelParent()
				lifetime, cancelLifetime := context.WithCancel(t.Context())
				defer cancelLifetime()
				if tc.parentTimeout > 0 {
					var cancel context.CancelFunc
					parent, cancel = context.WithTimeout(parent, tc.parentTimeout)
					defer cancel()
				}
				if tc.lifetimeTimeout > 0 {
					var cancel context.CancelFunc
					lifetime, cancel = context.WithTimeout(lifetime, tc.lifetimeTimeout)
					defer cancel()
				}
				if tc.cancelAfter > 0 {
					go func() {
						time.Sleep(tc.cancelAfter)
						if tc.cancelLifetime {
							cancelLifetime()
						} else {
							cancelParent()
						}
					}()
				}
				var calls int64
				transport := qualificationTestRoundTripper(func(r *http.Request) (*http.Response, error) {
					calls++
					select {
					case <-r.Context().Done():
						return nil, r.Context().Err()
					case <-time.After(tc.responseDelay):
					}
					var data any
					if r.URL.Path == "/graphql" {
						data = metadataPairFixture()
					} else {
						n, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/pulls/"), 10, 64)
						if err != nil {
							t.Fatal(err)
						}
						data = qualificationMetadataREST(n)
					}
					body, err := json.Marshal(data)
					if err != nil {
						t.Fatal(err)
					}
					return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}, nil
				})
				g := &GitHub{token: "synthetic", baseURL: "https://api.github.com", httpClient: &http.Client{Transport: transport}, quota: NewGitHubQuota()}
				ctx := WithGitHubDispatchBudget(parent, lifetime)
				start := time.Now()
				got, err := g.QualifyMetadataPair(ctx, 20, "owner/repo", [2]int64{7, 8})
				wantErr := context.DeadlineExceeded
				if tc.cancelAfter > 0 {
					wantErr = context.Canceled
				}
				if !errors.Is(err, wantErr) || GitHubBackoffEligible(err) {
					t.Fatalf("lost diagnostic cancellation classification: %v, wanted %v", err, wantErr)
				}
				if err == nil || got.State != "refused" || got.Requests != tc.wantCalls || calls != tc.wantCalls || time.Since(start) != tc.wantElapsed {
					t.Fatalf("result=%+v calls=%d want=%d elapsed=%v want=%v err=%v", got, calls, tc.wantCalls, time.Since(start), tc.wantElapsed, err)
				}
			})
		})
	}
}
