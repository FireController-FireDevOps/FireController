package client_test

import (
	"errors"
	"fmt"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"net/http"
	"testing"
)

func TestHostWakeStreamUsesSharedEventIdentityAndPreservesCursor(t *testing.T) {
	s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-FC-Wake-Pause") != "1" || r.Header.Get("X-FC-Host-Wake-Job-IDs") != "1" {
			t.Error("stream omitted canonical pause and job identity capabilities")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Query().Get("cursor") {
		case "start":
			fmt.Fprint(w, "event: host-wake\nid: pause\ndata: {\"items\":[{\"worker_id\":\"worker-one\",\"kind\":\"codex\",\"target\":\"chat\",\"claim_generation\":1,\"sequence\":2,\"event_type\":\"worker.pause_requested\"}],\"next_cursor\":\"pause\",\"has_more\":false}\n\n")
		case "pause":
			fmt.Fprint(w, "event: host-wake\nid: resume\ndata: {\"items\":[{\"worker_id\":\"worker-one\",\"kind\":\"codex\",\"target\":\"chat\",\"claim_generation\":1,\"sequence\":3,\"event_type\":\"worker.resumed\"}],\"next_cursor\":\"resume\",\"has_more\":false}\n\n")
		default:
			t.Errorf("unexpected cursor %q", r.URL.Query().Get("cursor"))
		}
	})
	c := newClient(t, s)
	cursor := "start"
	for i, event := range []string{"worker.pause_requested", "worker.resumed"} {
		expectedCursor := []string{"pause", "resume"}[i]
		p, err := c.WaitForHostWake(t.Context(), "host-one", cursor, 1, 1)
		if err != nil || len(p.Items) != 1 || p.Items[0].EventType != event || p.Items[0].JobID != "" ||
			p.Items[0].Sequence != int64(i+2) || p.NextCursor != expectedCursor {
			t.Fatalf("wrong event or cursor: %+v (%v)", p, err)
		}
		cursor = p.NextCursor
	}
}

func TestHostWakeStreamRejectsInvalidEventIdentityBeforeDelivery(t *testing.T) {
	for _, tc := range []struct{ event, extra string }{
		{"worker.pause_requested", `,"job_id":"job-42"`},
		{"worker.resumed", `,"job_id":"job-42"`},
		{"unknown.event", ""},
	} {
		t.Run(tc.event, func(t *testing.T) {
			s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: host-wake\nid: next\ndata: {\"items\":[{\"worker_id\":\"worker-one\",\"kind\":\"codex\",\"target\":\"chat\",\"claim_generation\":1,\"sequence\":2,\"event_type\":%q%s}],\"next_cursor\":\"next\",\"has_more\":false}\n\n", tc.event, tc.extra)
			})
			c := newClient(t, s)
			page, err := c.WaitForHostWake(t.Context(), "host-one", "start", 1, 1)
			var failure *client.Error
			if page.Items != nil || page.NextCursor != "" || !errors.As(err, &failure) || failure.Code != "invalid_response" {
				t.Fatalf("invalid event advanced delivery: %+v (%v)", page, err)
			}
		})
	}
}
