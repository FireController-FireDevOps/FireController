package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// Coordination refusals say plainly what is wrong instead of the generic
// access wording, without echoing the service's own text.
func TestCoordinationRefusalsExplainThemselves(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
		want   string
	}{
		{"no_role_holder", 409, "no active holder"},
		{"job_unassigned", 409, "no assignee"},
		{"last_operator", 409, "only one that receives"},
		{"role_limit", 409, "64 role names"},
		{"not_found", 404, "does not exist"},
		{"job_not_found", 404, "does not exist"},
		{"primary_job_assignment_conflict", 409, "not assigned"},
		{"empty_edit", 400, "no fields"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				write(w, tc.status, map[string]any{"error": map[string]any{"code": tc.code, "message": "PRIVATE service prose"}, "request_id": "request-one"})
			}))
			defer server.Close()
			c := newClient(t, server)
			defer c.Close()
			_, err := c.Worker(t.Context())
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Code != tc.code || !strings.Contains(failure.Message, tc.want) || strings.Contains(failure.Message+failure.Action, "PRIVATE") || strings.Contains(failure.Action, "current access") {
				t.Fatal(failure, err)
			}
		})
	}
}

// From #228: only real import conflicts ask for a fresh preview.
func TestImportConflictRefusalAsksForFreshPreview(t *testing.T) {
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
