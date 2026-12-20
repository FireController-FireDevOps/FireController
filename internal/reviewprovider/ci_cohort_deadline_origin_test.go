package reviewprovider

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestCICohortRequestDeadlineOrigin(t *testing.T) {
	for _, requestFirst := range []bool{true, false} {
		caller, cancel := context.WithCancel(t.Context())
		defer cancel()
		var request context.Context
		var finish func(error)
		if requestFirst {
			var err error
			request, finish, err = beginGitHubRead(caller, "/graphql", time.Now(), time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			<-request.Done()
		} else {
			parent, stopParent := context.WithDeadline(caller, time.Now().Add(-time.Second))
			defer stopParent()
			if _, _, err := beginGitHubRead(parent, "/graphql", time.Now(), time.Minute); err == nil {
				t.Fatal("expired parent started a request")
			}
			request, finish = parent, func(error) {}
		}
		failure := providerTransportError(request, request.Err(), false)
		finish(failure)
		cancel()
		if failure.Status != http.StatusRequestTimeout || failure.requestDeadline != requestFirst ||
			failure.cause != context.DeadlineExceeded || GitHubBackoffEligible(failure) {
			t.Fatalf("request timer first=%t: status=%d request deadline=%t captured cause=%v", requestFirst, failure.Status, failure.requestDeadline, failure.cause)
		}
	}
}
