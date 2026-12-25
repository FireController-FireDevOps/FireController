package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestSelectedGuardedRevisionRefusalRecovery(t *testing.T) {
	for _, code := range []string{"revision_conflict", "checklist_revision_conflict", "job_workstream_revision_conflict", "note_revision_conflict", "primary_job_revision_conflict", "project_presentation_revision_conflict", "publication_revision_conflict", "summary_revision_conflict", "worker_pause_revision_conflict", "idempotency_conflict", "forbidden", "future_revision_conflict"} {
		t.Run(code, func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				calls.Add(1)
				write(w, 409, map[string]any{"error": map[string]any{"code": code, "message": "PRIVATE provider prose", "details": map[string]any{"current_revision": 7, "unexpected": "PRIVATE detail"}}, "request_id": "request-one"})
			}))
			defer server.Close()
			c := newClient(t, server)
			defer c.Close()
			_, err := c.Worker(t.Context())
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Code != code || failure.Status != 409 || failure.OutcomeUnknown || failure.RequestID != "request-one" || calls.Load() != 1 {
				t.Fatal("refusal classification changed", failure, calls.Load())
			}
			details, ok := failure.Details.(map[string]any)
			if !ok || len(details) != 1 || details["current_revision"] != int64(7) || strings.Contains(failure.Message+failure.Action, "PRIVATE") {
				t.Fatal("unsafe conflict detail")
			}
			guarded := code != "idempotency_conflict" && code != "forbidden" && code != "future_revision_conflict"
			if guarded != strings.Contains(failure.Action, "preserve concurrent edits") {
				t.Fatal("wrong guarded recovery", failure.Action)
			}
			if guarded && !strings.Contains(failure.Action, "new idempotency key") {
				t.Fatal("missing explicit recovery")
			}
		})
	}
}
