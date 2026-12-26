package client_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWorkerPresenceBoundedExactRead(t *testing.T) {
	const seenAt = "2026-12-14T00:59:00Z"
	const valid = `{"project_id":"project-one","evaluated_at":"2026-12-14T01:00:00Z","observed_since":"2026-12-14T00:00:00Z","complete":false,"items":[{"worker_id":"worker-other","attached":false,"last_seen_at":null}]}`
	for _, tc := range []struct {
		name, body string
		ok         bool
		attached   bool
		lastSeenAt string
	}{
		{"unknown contact", valid, true, false, ""},
		{"attached", strings.Replace(strings.Replace(valid, `"attached":false`, `"attached":true`, 1), `null`, `"`+seenAt+`"`, 1), true, true, seenAt},
		{"detached with known contact", strings.Replace(valid, `null`, `"`+seenAt+`"`, 1), true, false, seenAt},
		{"missing complete", strings.Replace(valid, `"complete":false,`, "", 1), false, false, ""},
		{"null complete", strings.Replace(valid, `"complete":false`, `"complete":null`, 1), false, false, ""},
		{"missing last seen", strings.Replace(valid, `,"last_seen_at":null`, "", 1), false, false, ""},
		{"missing attached", strings.Replace(valid, `"attached":false,`, "", 1), false, false, ""},
		{"null attached", strings.Replace(valid, `"attached":false`, `"attached":null`, 1), false, false, ""},
		{"attached without timestamp", strings.Replace(valid, `"attached":false`, `"attached":true`, 1), false, false, ""},
		{"invalid timestamp", strings.Replace(valid, `null`, `"not-a-time"`, 1), false, false, ""},
		{"wrong project", strings.Replace(valid, "project-one", "project-other", 1), false, false, ""},
		{"wrong worker", strings.Replace(valid, "worker-other", "worker-another", 1), false, false, ""},
		{"unknown field", strings.Replace(valid, `"attached":false,`, `"attached":false,"unknown":false,`, 1), false, false, ""},
		{"duplicate field", strings.Replace(valid, `"attached":false,`, `"attached":false,"attached":false,`, 1), false, false, ""},
		{"oversized", valid + strings.Repeat(" ", 4096), false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				calls.Add(1)
				if r.Method != "GET" || r.URL.Path != "/api/v1/projects/project-one/workers/presence" ||
					r.URL.Query().Get("worker_ids") != "worker-other" || len(r.URL.Query()) != 1 ||
					r.Header.Get("X-FC-Worker") != "worker-one" || r.Header.Get("Authorization") != "Bearer "+testToken {
					t.Errorf("changed scope or selector: %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer service.Close()
			c := newClient(t, service)
			value, err := c.WorkerPresence(t.Context(), "worker-other")
			if tc.ok {
				if err != nil || len(value.Items) != 1 || value.Items[0].WorkerID != "worker-other" || value.Complete {
					t.Fatalf("presence = %+v, %v", value, err)
				}
				item := value.Items[0]
				if item.Attached != tc.attached {
					t.Fatalf("attached = %t, want %t", item.Attached, tc.attached)
				}
				if tc.lastSeenAt == "" {
					if item.LastSeenAt != nil {
						t.Fatalf("last seen = %q, want nil", *item.LastSeenAt)
					}
				} else if item.LastSeenAt == nil || *item.LastSeenAt != tc.lastSeenAt {
					t.Fatalf("last seen = %v, want %q", item.LastSeenAt, tc.lastSeenAt)
				}
			} else if err == nil {
				t.Fatalf("accepted invalid presence: %+v", value)
			}
			if calls.Load() != 1 {
				t.Fatalf("calls = %d", calls.Load())
			}
			for _, bad := range []string{"worker-other,worker-third", "", "worker/other"} {
				if _, err = c.WorkerPresence(t.Context(), bad); err == nil {
					t.Fatal("accepted invalid single-worker selector")
				}
			}
			if calls.Load() != 1 {
				t.Fatal("invalid local selector dispatched")
			}
		})
	}
}

func TestWorkerPresenceMountedSameProjectRead(t *testing.T) {
	f := newMutationFixture(t)
	service := httptest.NewServer(f.handler)
	defer service.Close()
	c := f.newClient(t, f.admin, f.sender, service.URL)
	value, err := c.WorkerPresence(t.Context(), f.recipient)
	if err != nil || len(value.Items) != 1 || value.Items[0].WorkerID != f.recipient || value.Items[0].Attached || value.Items[0].LastSeenAt != nil {
		t.Fatalf("presence = %+v, %v", value, err)
	}
	_, err = c.WorkerPresence(t.Context(), "worker-absent")
	checkError(t, err, "not_found")
}
