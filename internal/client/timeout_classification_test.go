package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

// Transport timers may fire before the enclosing command timer. They remain
// deadlines, and dispatched mutations retain uncertainty in either ordering.
func TestTransportTimeoutBeforeContextRetainsDeadlineClassification(t *testing.T) {
	for _, phase := range []string{"headers", "body"} {
		for _, mutation := range []bool{false, true} {
			t.Run(phase+map[bool]string{false: "/read", true: "/mutation"}[mutation], func(t *testing.T) {
				service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					if phase == "body" {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(200)
						_, _ = w.Write([]byte("{"))
						w.(http.Flusher).Flush()
					}
					<-r.Context().Done()
				}))
				defer service.Close()
				base, err := url.Parse(service.URL)
				if err != nil {
					t.Fatal(err)
				}
				transport := &http.Transport{ResponseHeaderTimeout: 20 * time.Millisecond}
				defer transport.CloseIdleConnections()
				c := &Client{identity: profile.Context{InstanceID: "instance-one", ProjectID: "project-one", WorkerID: "worker-one"}, base: base, token: "synthetic-timeout-credential", transport: transport, http: &http.Client{Transport: transport, Timeout: 80 * time.Millisecond}}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				var result map[string]string
				if mutation {
					err = c.mutate(ctx, "POST", c.projectPath("jobs"), "explicit-timeout-key", map[string]string{"title": "Bounded request"}, 200, &result)
				} else {
					err = c.get(ctx, c.projectPath("workers"), nil, true, &result)
				}
				var failure *Error
				if ctx.Err() != nil || !errors.As(err, &failure) || failure.Code != "deadline_exceeded" || failure.OutcomeUnknown != mutation {
					t.Fatalf("transport timeout classification: context=%v error=%+v", ctx.Err(), err)
				}
			})
		}
	}
}

func TestActionsDiagnosticHeaderBudgetIsRequestOwned(t *testing.T) {
	const pooledHeaderBudget = 25 * time.Millisecond
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Prefer") != "" || r.Header.Get("Idempotency-Key") != "" {
			t.Error("diagnostic sent wait or mutation headers")
		}
		select {
		case <-time.After(100 * time.Millisecond):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{}")
		case <-r.Context().Done():
		}
	}))
	defer service.Close()
	base, err := url.Parse(service.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{ResponseHeaderTimeout: pooledHeaderBudget}
	defer transport.CloseIdleConnections()
	c := &Client{identity: profile.Context{InstanceID: "instance-one", ProjectID: "project-one", WorkerID: "worker-one"}, base: base, token: "synthetic-timeout-credential", transport: transport, http: &http.Client{Transport: transport, Timeout: requestTimeout}}
	read := func(ctx context.Context, name string, budget time.Duration) error {
		return c.requestWithTimeout(ctx, http.MethodPost, c.projectPath("reviews", name, "observe"), nil, true, "", []byte("{}"), http.StatusOK, false, new(map[string]any), 1024, decodeReviewResponse, nil, budget)
	}
	publicReads := []struct {
		name string
		call func(context.Context) error
	}{
		{"actions-liveness", func(ctx context.Context) error {
			_, err := c.ActionsLiveness(ctx, ActionsDiagnosticOptions{})
			return err
		}},
		{"actions-run", func(ctx context.Context) error {
			_, err := c.ActionsRun(ctx, ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2})
			return err
		}},
		{"actions-job-log", func(ctx context.Context) error {
			_, err := c.ActionsJobLog(ctx, ActionsJobLogOptions{JobID: 101})
			return err
		}},
	}
	for _, test := range publicReads {
		var failure *Error
		// The server returns {} after the pooled header timeout would expire.
		// Only receiving and parsing that delayed response can yield invalid_response.
		if err := test.call(t.Context()); !errors.As(err, &failure) || failure.Code != "invalid_response" {
			t.Errorf("%s did not receive delayed response with its public header budget: %v", test.name, err)
		}
	}
	if transport.ResponseHeaderTimeout != pooledHeaderBudget || c.http.Transport != transport || c.http.Timeout != requestTimeout {
		t.Fatal("diagnostic mutated the shared client or transport")
	}
	if err := read(t.Context(), "ordinary", requestTimeout); err == nil {
		t.Fatal("ordinary request lost its original header timeout")
	}
	// Remove the competing header timer: the caller deadline must be the
	// reason the same delayed response is not received.
	noHeaderTimer := &http.Transport{}
	defer noHeaderTimer.CloseIdleConnections()
	deadlineClient := *c
	deadlineClient.transport = noHeaderTimer
	deadlineClient.http = &http.Client{Transport: noHeaderTimer, Timeout: requestTimeout}
	var failure *Error
	if _, err := deadlineClient.ActionsRun(t.Context(), ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2}); !errors.As(err, &failure) || failure.Code != "invalid_response" {
		t.Fatalf("control request did not receive the delayed response: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	failure = nil
	if _, err := deadlineClient.ActionsRun(ctx, ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2}); !errors.Is(ctx.Err(), context.DeadlineExceeded) || !errors.As(err, &failure) || failure.Code != "deadline_exceeded" {
		t.Fatalf("caller deadline was not retained: context=%v error=%v", ctx.Err(), err)
	}
}
