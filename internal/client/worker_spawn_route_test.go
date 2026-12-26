package client_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestNextWorkerLaunchRecognizesOnlyMissingRoute(t *testing.T) {
	for _, tc := range []struct {
		name, code, message, want string
		status                    int
	}{
		{name: "browser fallback", code: "not_found", message: "This browser resource is unavailable.", status: 404, want: "unsupported_operation"},
		{name: "API fallback", code: "not_found", message: "This API capability is unavailable.", status: 404, want: "unsupported_operation"},
		{name: "plain router fallback", status: 404, want: "unsupported_operation"},
		{name: "project missing", code: "not_found", message: "The selected project is unavailable.", status: 404, want: "not_found"},
		{name: "access refused", code: "forbidden", message: "Check project access.", status: 403, want: "forbidden"},
		{name: "empty successful queue", status: 200},
		{name: "pending launch", status: 200, message: "worker_launch_fixture"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				if tc.status == 200 {
					write(w, 200, map[string]string{"launch_id": tc.message})
				} else if tc.code == "" {
					http.NotFound(w, r)
				} else {
					core.WriteError(w, core.Fail(tc.code, tc.message, tc.status))
				}
			}))
			defer service.Close()

			launch, err := newClient(t, service).NextWorkerLaunch(t.Context(), "host")
			if tc.want == "" {
				if err != nil || launch != tc.message {
					t.Fatalf("unexpected successful queue read: %q, %v", launch, err)
				}
				return
			}
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Code != tc.want || failure.Status != tc.status {
				t.Fatalf("got %v, want %d %s", err, tc.status, tc.want)
			}
		})
	}
}

func TestNextWorkerLaunchPlainRouterBodyContextError(t *testing.T) {
	for _, name := range []string{"canceled", "deadline_exceeded"} {
		t.Run(name, func(t *testing.T) {
			headers := make(chan struct{})
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusNotFound)
				w.(http.Flusher).Flush()
				close(headers)
				<-r.Context().Done()
			}))
			defer service.Close()
			c := newClient(t, service)
			var ctx context.Context
			var cancel context.CancelFunc
			if name == "canceled" {
				ctx, cancel = context.WithCancel(t.Context())
			} else {
				ctx, cancel = context.WithTimeout(t.Context(), time.Second)
			}
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := c.NextWorkerLaunch(ctx, "host")
				result <- err
			}()
			select {
			case <-headers:
			case <-time.After(3 * time.Second):
				t.Fatal("router refusal headers did not arrive")
			}
			if name == "canceled" {
				cancel()
			}
			select {
			case err := <-result:
				var failure *client.Error
				if !errors.As(err, &failure) || failure.Code != name {
					t.Fatalf("plain router body read: got %v, want %s", err, name)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("canceled body read did not return")
			}
		})
	}
}
