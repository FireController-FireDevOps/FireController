package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestSelectedImportConflictRefusalDoesNotInventReplay(t *testing.T) {
	for _, tc := range []struct {
		code      string
		status    int
		wantFresh bool
	}{
		{"coordination_import_conflict", 409, true}, {"import_preview_mismatch", 409, true}, {"map_import_conflict", 409, true},
		{"coordination_import_conflict", 403, false}, {"idempotency_conflict", 409, false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				write(w, tc.status, map[string]any{"error": map[string]any{"code": tc.code, "message": "PRIVATE original prose"}, "request_id": "request-one"})
			}))
			defer server.Close()
			c := newClient(t, server)
			defer c.Close()
			_, err := c.Worker(t.Context())
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Code != tc.code || failure.OutcomeUnknown || strings.Contains(failure.Action+failure.Message, "PRIVATE") {
				t.Fatal(failure, err)
			}
			if tc.wantFresh != strings.Contains(failure.Action, "fresh preview") {
				t.Fatal("incorrect conflict guidance", failure.Action)
			}
			if tc.wantFresh && !strings.Contains(failure.Action, "earlier uncertain apply using its original request, key and binding") {
				t.Fatal("lost recovery guard", failure.Action)
			}
		})
	}
}
