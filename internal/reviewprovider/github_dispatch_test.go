package reviewprovider

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestGitHubDispatchCollectionValuesAndRequestLifetime(t *testing.T) {
	type valueKey string
	const shared = valueKey("shared")
	const lifetimeOnly = valueKey("lifetime")
	const collectionOnly = valueKey("collection")

	for _, mode := range []string{"request_budget", "lifetime_shutdown", "explicit_collection_cancel", "lifetime_deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := context.WithValue(context.WithValue(t.Context(), shared, "old"), lifetimeOnly, "inherited")
				stopCause := errors.New("lifetime shutdown")
				lifetime, shutdown := context.WithCancelCause(base)
				defer shutdown(nil)
				lifetimeCtx := context.Context(lifetime)
				var earliest time.Time
				if mode == "lifetime_deadline" {
					earliest = time.Now().Add(2 * time.Second)
					var stop context.CancelFunc
					lifetimeCtx, stop = context.WithDeadlineCause(lifetime, earliest, stopCause)
					defer stop()
				} else {
					earliest = time.Now().Add(3 * time.Second)
				}
				collection, stopCollection := context.WithTimeout(lifetimeCtx, time.Second)
				defer stopCollection()
				ctx := context.WithValue(context.WithValue(collection, shared, "new"), collectionOnly, "collection-specific")
				ctx = WithGitHubDispatchBudget(ctx, lifetimeCtx)
				request, finish, err := beginGitHubRead(ctx, "/graphql", time.Now(), 3*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				defer finish(nil)
				if request.Value(shared) != "new" || request.Value(lifetimeOnly) != "inherited" || request.Value(collectionOnly) != "collection-specific" {
					t.Fatal("request lost collection-specific or inherited lifetime values")
				}
				if d, ok := request.Deadline(); !ok || !d.Equal(earliest) {
					t.Fatalf("request deadline=%v, want %v", d, earliest)
				}

				// Derived HTTP contexts must retain the request's cancellation
				// rather than accidentally inheriting the collection's cause.
				child, stopChild := context.WithCancel(request)
				defer stopChild()

				var wantCause, wantErr error
				switch mode {
				case "request_budget":
					<-collection.Done()
					if request.Err() != nil || child.Err() != nil || context.Cause(request) != nil {
						t.Fatal("collection timeout canceled admitted request")
					}
					wantCause, wantErr = githubDispatchDeadline, context.DeadlineExceeded
				case "lifetime_shutdown":
					shutdown(stopCause)
					wantCause, wantErr = stopCause, context.Canceled
				case "explicit_collection_cancel":
					stopCollection()
					wantCause, wantErr = context.Canceled, context.Canceled
				case "lifetime_deadline":
					<-collection.Done()
					if request.Err() != nil || child.Err() != nil {
						t.Fatal("collection timeout canceled admitted request")
					}
					wantCause, wantErr = stopCause, context.DeadlineExceeded
				}
				<-request.Done()
				<-child.Done()
				if request.Err() != wantErr || child.Err() != wantErr || context.Cause(request) != wantCause || context.Cause(child) != wantCause {
					t.Fatalf("request err/cause=%v/%v, child=%v/%v, want %v/%v", request.Err(), context.Cause(request), child.Err(), context.Cause(child), wantErr, wantCause)
				}
				failure := providerTransportError(request, request.Err(), false)
				if IsGitHubRequestDeadline(failure) != (mode == "request_budget") || GitHubBackoffEligible(failure) {
					t.Fatal("incorrect dispatch deadline classification", failure)
				}
			})
		})
	}
}
