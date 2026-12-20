package reviewprovider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type singletonDeadlineTransport func(*http.Request) (*http.Response, error)

func (f singletonDeadlineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type singletonDeadlineBody struct{ ctx context.Context }

func (b singletonDeadlineBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func TestCICohortSingletonRESTDeadlineScope(t *testing.T) {
	const timeout = 15 * time.Millisecond
	for _, tc := range []struct {
		name        string
		batch       bool
		status      int
		wantLocal   bool
		wantBackoff bool
	}{
		{"cohort headers", true, http.StatusRequestTimeout, true, false},
		{"cohort body", true, http.StatusRequestTimeout, true, false},
		{"cohort transport", true, 0, false, true},
		{"cohort HTTP busy", true, http.StatusServiceUnavailable, false, true},
		{"noncohort headers", false, http.StatusRequestTimeout, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stop := &ciBatchStop{cancel: cancel}
				if tc.batch {
					ctx = context.WithValue(ctx, ciBatchStopKey{}, stop)
				}
				peer, peerDone := context.WithCancel(ctx)
				defer peerDone()

				transport := singletonDeadlineTransport(func(r *http.Request) (*http.Response, error) {
					switch tc.name {
					case "cohort HTTP busy":
						return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: http.NoBody}, nil
					case "cohort transport":
						return nil, errors.New("synthetic transport failure")
					case "cohort body":
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(singletonDeadlineBody{r.Context()})}, nil
					default:
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
				})
				g := &GitHub{baseURL: "https://example.invalid", httpClient: &http.Client{Transport: transport, Timeout: timeout}}
				head := strings.Repeat("a", 40)
				_, err := g.ciSuiteCount(ctx, "/repos/owner/example/commits/"+head+"/check-suites", head, &actionsBudget{})
				var failure *Error
				if !errors.As(err, &failure) || failure.Status != tc.status || failure.requestDeadline != tc.wantLocal || GitHubBackoffEligible(err) != tc.wantBackoff {
					t.Fatalf("unexpected timeout/backoff classification: error=%+v local=%v shared=%v", err, failure != nil && failure.requestDeadline, GitHubBackoffEligible(err))
				}
				if ctx.Err() != nil || g.httpClient.Timeout != timeout {
					t.Fatal("singleton changed the outer context or shared client")
				}
				noteCIBatchFailure(ctx, err)
				wantStop := tc.batch && tc.wantBackoff
				if (stop.failure() != nil) != wantStop || (peer.Err() != nil) != wantStop {
					t.Fatalf("unexpected batch stop=%v peer=%v", stop.failure(), peer.Err())
				}
			})
		})
	}
}
