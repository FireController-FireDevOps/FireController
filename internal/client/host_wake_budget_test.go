package client_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestHostWakeBoundedReadsPreserveGatewayStatus(t *testing.T) {
	for _, tt := range []struct {
		status      int
		media, body string
		want        int
	}{
		{429, "text/plain", "rate limited", 429},
		{429, "application/json", "invalid", 429},
		{200, "text/plain", "invalid", 0},
		{200, "application/json", "invalid", 0},
	} {
		t.Run(fmt.Sprintf("%d/%s", tt.status, tt.media), func(t *testing.T) {
			s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tt.media)
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			})
			c := newClient(t, s)
			_, head := c.HostWakeHead(t.Context(), "host-one")
			_, claim := c.RevalidateHostWake(t.Context(), "host-one", "worker-one", 1, 2)
			for name, err := range map[string]error{"head": head, "claim": claim} {
				var e *client.Error
				if !errors.As(err, &e) || e.Status != tt.want || e.Code != "invalid_response" {
					t.Errorf("%s: got %v, want invalid_response status %d", name, err, tt.want)
				}
			}
		})
	}
}
func TestHostWakeRefusalRetainsStatusAfterBodyDeadline(t *testing.T) {
	for _, read := range []string{"claim", "stream"} {
		for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
			t.Run(fmt.Sprintf("%s/%d", read, status), func(t *testing.T) {
				t.Parallel()
				s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					fmt.Fprint(w, "{")
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				})
				c := newClient(t, s)
				ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				defer cancel()
				var err error
				if read == "claim" {
					_, err = c.RevalidateHostWake(ctx, "host-one", "worker-one", 1, 2)
				} else {
					err = c.StreamHostWake(ctx, "host-one", "start", func(client.HostWakeAttentionPage) error {
						t.Error("refusal must not deliver a page")
						return nil
					})
				}
				var failure *client.Error
				if !errors.As(err, &failure) || failure.Code != "deadline_exceeded" || failure.Status != status {
					t.Fatalf("got %v, want deadline_exceeded with HTTP status %d", err, status)
				}
			})
		}
	}
}

func TestHostWakeWireBudgetReconnectsFromDeliveredCursor(t *testing.T) {
	s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Query().Get("cursor") {
		case "start":
			// Four complete frames of 1 MiB - 1 byte; frame five is
			// clipped by the wire budget before it can deliver a cursor.
			for i := 1; i <= 5; i++ {
				cursor := fmt.Sprintf("page%d", i)
				frame := fmt.Sprintf("event: host-wake\nid: %s\ndata: {\"items\":[],\"next_cursor\":\"%s\",\"has_more\":false}\n\n", cursor, cursor)
				if _, err := fmt.Fprint(w, ":"+strings.Repeat("x", (1<<20)-3-len(frame))+"\n"+frame); err != nil {
					return
				}
			}
		case "page4":
			fmt.Fprint(w, "event: host-wake\nid: page5\ndata: {\"items\":[],\"next_cursor\":\"page5\",\"has_more\":false}\n\n")
		default:
			t.Errorf("unexpected cursor %q", r.URL.Query().Get("cursor"))
		}
	})
	c := newClient(t, s)
	cursor := "start"
	deliver := func(p client.HostWakeAttentionPage) error { cursor = p.NextCursor; return nil }
	err := c.StreamHostWake(t.Context(), "host-one", cursor, deliver)
	var e *client.Error
	if !errors.As(err, &e) || e.Code != "host_wake_stream_budget_spent" || cursor != "page4" {
		t.Fatalf("got cursor %s, err %v", cursor, err)
	}
	sentinel := errors.New("done")
	err = c.StreamHostWake(t.Context(), "host-one", cursor, func(p client.HostWakeAttentionPage) error { _ = deliver(p); return sentinel })
	if !errors.Is(err, sentinel) || cursor != "page5" {
		t.Fatalf("got cursor %s, err %v", cursor, err)
	}
}
func TestHostWakeMalformedAndOversizedFramesStayTerminal(t *testing.T) {
	for name, body := range map[string]string{"oversized": ":" + strings.Repeat("x", 1<<20) + "\n\n", "malformed": "event: host-wake\nid: cursor\ndata: broken\n\n"} {
		t.Run(name, func(t *testing.T) {
			s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, body)
			})
			c := newClient(t, s)
			err := c.StreamHostWake(t.Context(), "host-one", "start", func(p client.HostWakeAttentionPage) error { t.Error("invalid frame delivered"); return nil })
			var e *client.Error
			if !errors.As(err, &e) || e.Code != "invalid_response" || e.Status != 0 {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestHostWakeStreamUsesSharedEventIdentityAndPreservesCursor(t *testing.T) {
	sentinel := errors.New("done")
	s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-FC-Wake-Pause") != "" {
			t.Error("stream must not opt into pause delivery")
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
		err := c.StreamHostWake(t.Context(), "host-one", cursor, func(p client.HostWakeAttentionPage) error {
			if len(p.Items) != 1 || p.Items[0].EventType != event || p.Items[0].JobID != "" ||
				p.Items[0].Sequence != int64(i+2) || p.NextCursor != expectedCursor {
				t.Fatalf("wrong event or cursor: %+v", p)
			}
			cursor = p.NextCursor
			return sentinel
		})
		if !errors.Is(err, sentinel) || cursor != expectedCursor {
			t.Fatalf("event %s not delivered: cursor %q (%v)", event, cursor, err)
		}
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
			delivered := false
			err := c.StreamHostWake(t.Context(), "host-one", "start", func(p client.HostWakeAttentionPage) error {
				delivered = true
				return errors.New("unexpected delivery")
			})
			var failure *client.Error
			if delivered || !errors.As(err, &failure) || failure.Code != "invalid_response" {
				t.Fatalf("invalid event advanced delivery: %t (%v)", delivered, err)
			}
		})
	}
}
