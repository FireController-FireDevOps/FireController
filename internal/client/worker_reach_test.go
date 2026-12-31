package client_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkerReachJoinsWakeLocationAndContact(t *testing.T) {
	seen := `"2026-12-24T09:00:00Z"`
	item := "worker-two"
	status := 200
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/instance":
			handshake(w)
		case "/api/v1/projects/project-one/workers/worker-two/wake-location":
			_, _ = w.Write([]byte(`{"worker_id":"worker-two","revision":0}`))
		case "/api/v1/projects/project-one/workers/presence":
			if status != 200 {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":{"code":"unavailable","message":"private diagnostic"},"request_id":"request_test"}`))
				return
			}
			if r.URL.Query().Get("worker_ids") != "worker-two" {
				t.Error("asked for another worker", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"project_id":"project-one","evaluated_at":"2026-12-24T09:01:00Z","observed_since":"2026-12-24T08:00:00Z","complete":true,"items":[{"worker_id":"` + item + `","attached":false,"last_seen_at":` + seen + `}]}`))
		default:
			t.Error("unexpected read", r.URL.Path)
		}
	}))
	defer server.Close()
	c := newClient(t, server)
	got, err := c.WorkerReach(t.Context(), "worker-two")
	if err != nil || got.Revision != 0 || got.ContactError != "" || got.Contact == nil || got.Contact.Attached || got.Contact.LastSeenAt == nil || *got.Contact.LastSeenAt != "2026-12-24T09:00:00Z" {
		t.Fatal(got, err)
	}
	seen = "null"
	if got, err = c.WorkerReach(t.Context(), "worker-two"); err != nil || got.Contact == nil || got.Contact.LastSeenAt != nil {
		t.Fatal(got, err)
	}
	item = "worker-one"
	if got, err = c.WorkerReach(t.Context(), "worker-two"); err != nil || got.WorkerID != "worker-two" || got.Contact != nil || got.ContactError == "" {
		t.Fatal("a failed connection check must keep the address and say so", got, err)
	}
	if !strings.Contains(got.ContactError, "invalid") {
		t.Fatal(got)
	}
	for code, want := range map[int]string{403: "denied", 503: "retry"} {
		status = code
		got, err = c.WorkerReach(t.Context(), "worker-two")
		if err != nil || got.WorkerID != "worker-two" || got.Contact != nil || !strings.Contains(got.ContactError, want) || strings.Contains(got.ContactError, "private") {
			t.Fatal(got, err)
		}
	}
}
