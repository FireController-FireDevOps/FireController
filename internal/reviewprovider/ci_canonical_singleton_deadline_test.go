package reviewprovider

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

type canonicalSingletonDeadlineBody struct{ ctx context.Context }

func (b canonicalSingletonDeadlineBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (canonicalSingletonDeadlineBody) Close() error { return nil }

func TestCISingletonRESTDeadlineDoesNotCancelPeer(t *testing.T) {
	const requestBudget = 25 * time.Millisecond
	for _, phase := range []string{"headers", "body"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			stop := &ciBatchStop{cancel: cancel}
			ctx = context.WithValue(ctx, ciBatchStopKey{}, stop)
			peer, stopPeer := context.WithCancel(ctx)
			defer stopPeer()

			client := &http.Client{Timeout: requestBudget, Transport: actionsRoundTrip(func(req *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(req.URL.Path, "/check-suites") {
					t.Fatalf("unexpected singleton read: %s", req.URL.Path)
				}
				if phase == "body" {
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: canonicalSingletonDeadlineBody{ctx: req.Context()}}, nil
				}
				<-req.Context().Done()
				return nil, req.Context().Err()
			})}
			g := &GitHub{baseURL: "https://fixture.invalid", httpClient: client}
			head := strings.Repeat("a", 40)
			_, err := g.ciSuiteCount(ctx, "/repos/fixture/project/commits/"+head+"/check-suites", head, &actionsBudget{})
			var failure *Error
			if !errors.As(err, &failure) || failure.Status != http.StatusRequestTimeout || !failure.requestDeadline || GitHubBackoffEligible(err) {
				t.Fatalf("expected a request-local deadline, got %v", err)
			}
			noteCIBatchFailure(ctx, err)
			if ctx.Err() != nil || peer.Err() != nil || stop.failure() != nil || client.Timeout != requestBudget {
				t.Fatalf("request-local deadline altered batch or shared client: outer=%v peer=%v batch=%v timeout=%v", ctx.Err(), peer.Err(), stop.failure(), client.Timeout)
			}
		})
	}
}
