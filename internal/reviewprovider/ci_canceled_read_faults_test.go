package reviewprovider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type cancelAfterReadBody struct {
	io.Reader
	cancel context.CancelFunc
}

func (b cancelAfterReadBody) Close() error { b.cancel(); return nil }

func TestCICohortClassifiedAuthorityFaultSurvivesCallerCancellation(t *testing.T) {
	for _, tc := range []struct {
		name              string
		status            int
		body, code, cause string
	}{
		{"invalid", http.StatusOK, `{"required_status_checks":7}`, "provider_invalid_response", "ci_provider_invalid_response_authority"},
		{"unauthorized", http.StatusForbidden, "", "provider_unauthorized", "ci_provider_unauthorized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker := isolatedCIReadTracker(t)
			target := ciObservationTarget()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reads := 0
			g := &GitHub{baseURL: "http://127.0.0.1:1", httpClient: &http.Client{
				Transport: actionsRoundTrip(func(r *http.Request) (*http.Response, error) {
					reads++
					if !strings.HasSuffix(r.URL.Path, "/protection") {
						t.Fatalf("unexpected fixture path: %s", r.URL.Path)
					}
					// The response has already arrived. Its body is closed
					// before the returned status or JSON is classified.
					return &http.Response{StatusCode: tc.status, Header: make(http.Header),
						Body: cancelAfterReadBody{Reader: strings.NewReader(tc.body), cancel: cancel}, Request: r}, nil
				}),
			}}
			cohort, err := g.NewCIGateCohort(t.Context(), []CITarget{target}, target.BaseRef)
			if err != nil {
				t.Fatal(err)
			}
			defer cohort.Close()
			out, err := cohort.ObserveCIGate(ctx, target, target.BaseRef)
			var failure *Error
			if ctx.Err() != context.Canceled || !errors.As(err, &failure) || failure.Code != tc.code || out.State != "unproven" || reads != 1 {
				t.Fatalf("fixture did not retain classified fault after cancellation: %+v %v reads=%d", out, err, reads)
			}
			if got, ok := trackedCIRead(t, tracker, target); !ok || got.count != 1 || got.cause != tc.cause {
				t.Fatalf("classified authority fault was not recorded: %+v present=%v", got, ok)
			}
		})
	}
}

func TestMergeGateCanceledIncompleteReadKeepsFaultStreak(t *testing.T) {
	tracker := isolatedCIReadTracker(t)
	target := ciObservationTarget()
	now := time.Now()
	failure := providerError("provider_invalid_response", "fixture invalid response", http.StatusOK, 0, false)
	tracker.record(target, "candidate", failure, now)
	before, ok := trackedCIRead(t, tracker, target)
	if !ok {
		t.Fatal("fixture streak missing")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// The gate can return an incomplete observation without an error.
	// Cancellation alone must not erase its previously observed fault.
	outcome := CIObservation{Target: target}
	new(ciReadCompletions).finish(ctx, &outcome, "merge_results", nil)
	if got, ok := trackedCIRead(t, tracker, target); !ok || got != before {
		t.Fatalf("canceled nil result cleared streak: %+v %v", got, ok)
	}
	new(ciReadCompletions).finish(ctx, &outcome, "candidate", failure)
	if got, ok := trackedCIRead(t, tracker, target); !ok || got.count != before.count+1 {
		t.Fatalf("actual classified error lost: %+v %v", got, ok)
	}
	// A real completed operation must clear the streak before the local
	// timeout is canceled by its defer.
	f := newCIObservationFixture(t, "conflicting")
	out, err := f.g.ObserveMergeGateCI(t.Context(), target, target.BaseRef, []RequiredCheck{{Context: "build", AppID: 10}}, testMergeGateContext, false)
	if err != nil || out.State != "unproven" {
		t.Fatalf("unexpected completed gate result %+v %v", out, err)
	}
	if got, ok := trackedCIRead(t, tracker, target); ok {
		t.Fatalf("completed read failed to clear streak: %+v", got)
	}
}

func TestBranchHeadRefusesAnAnswerAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g := &GitHub{baseURL: "http://127.0.0.1:1", httpClient: &http.Client{Transport: actionsRoundTrip(func(r *http.Request) (*http.Response, error) {
		body := `{"name":"main","commit":{"sha":"` + strings.Repeat("a", 40) + `"}}`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: cancelAfterReadBody{strings.NewReader(body), cancel}, Request: r}, nil
	})}}
	if sha, err := g.BranchHead(ctx, "owner/repo", "main"); sha != "" || err == nil {
		t.Fatalf("got %q, %v", sha, err)
	}
}
