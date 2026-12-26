package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestWakeReminderCadenceBoundsBothReads(t *testing.T) {
	for _, tc := range []struct {
		name         string
		first, every int
		valid        bool
	}{
		{"defaults", 0, 0, true},
		{"valid", 1, 30 * 24 * 60 * 60, true},
		{"negative_first", -1, 0, false},
		{"negative_every", 0, -1, false},
		{"oversized_first", 30*24*60*60 + 1, 0, false},
		{"oversized_every", 0, 30*24*60*60 + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				if r.URL.Path == "/api/v1/projects/project-one/inbox/worker-one/wake-digest" {
					write(w, http.StatusOK, client.WakeInboxDigest{ReminderFirstSeconds: tc.first, ReminderEverySeconds: tc.every})
				} else if r.URL.Path == "/api/v1/projects/project-one/wake/backlog" {
					write(w, http.StatusOK, client.HostWakeBacklogPage{Items: []client.HostWakeBacklogItem{
						{WorkerID: "worker-one", Kind: "codex", Target: "chat", ClaimGeneration: 1, OldestAt: time.Now().UTC().Format(time.RFC3339Nano), ReminderFirstSeconds: tc.first, ReminderEverySeconds: tc.every},
					}})
				} else {
					t.Error("unexpected wake read", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer s.Close()
			c := newClient(t, s)
			d, digestErr := c.WakeInboxDigest(t.Context())
			_, backlogErr := c.HostWakeBacklog(t.Context(), "host", "")
			for _, err := range []error{digestErr, backlogErr} {
				if tc.valid {
					if err != nil {
						t.Fatal("valid cadence refused", err)
					}
				} else {
					var failure *client.Error
					if !errors.As(err, &failure) || failure.Code != "invalid_response" {
						t.Fatal("unsafe cadence accepted", err)
					}
				}
			}
			if tc.valid {
				first, every := d.ReminderCadence()
				if tc.first == 0 && (first != time.Hour || every != 4*time.Hour) ||
					tc.first != 0 && (first != time.Second || every != 30*24*time.Hour) {
					t.Fatal("cadence changed", first, every)
				}
			}
		})
	}
}
