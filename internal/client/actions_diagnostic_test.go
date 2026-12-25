package client_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func actionsClientSample() client.ActionsDiagnostic {
	return client.ActionsDiagnostic{ProjectID: "project-one", Repository: "owner/repo", RepositoryID: 81, ObservedAt: "2026-11-17T12:00:00Z", AgeHours: 24, Limit: 10, Scanned: 3, Aged: 2, Omitted: 1, Capacity: "unknown", Completeness: "non_atomic_status_buckets", Runs: []client.ActionsDiagnosticRun{{ID: 11, CheckSuiteID: 22, WorkflowID: 33, RunNumber: 44, RunAttempt: 2, HeadSHA: strings.Repeat("a", 40), Event: "pull_request", Status: "queued", CreatedAt: "2026-09-14T12:00:00Z", UpdatedAt: "2026-09-15T12:00:00Z"}}}
}

func TestActionsDiagnosticClientBoundPostDefaultsAndNoInvalidInputRequest(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/api/v1/projects/project-one/reviews/actions-liveness/observe" || r.URL.RawQuery != "" || r.Header.Get("Idempotency-Key") != "" || r.Header.Get("Authorization") != "Bearer "+testToken || r.Header.Get("X-FC-Instance") != "instance-one" || r.Header.Get("X-FC-Worker") != "worker-one" {
			t.Error("lost read binding or gained mutation key")
		}
		var request client.ActionsDiagnosticOptions
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Error("invalid request body")
		}
		if request != (client.ActionsDiagnosticOptions{AgeHours: 24, Limit: 10}) && request != (client.ActionsDiagnosticOptions{AgeHours: 720, Limit: 20}) {
			t.Error("unexpected selector", request)
		}
		response := actionsClientSample()
		response.AgeHours = request.AgeHours
		response.Limit = request.Limit
		write(w, 200, response)
	}))
	defer server.Close()
	c := newClient(t, server)
	for _, options := range []client.ActionsDiagnosticOptions{{}, {AgeHours: 720, Limit: 20}} {
		result, err := c.ActionsLiveness(t.Context(), options)
		if err != nil || result.RepositoryID != 81 || result.Runs[0].RunAttempt != 2 || result.Omitted != 1 || result.Capacity != "unknown" {
			t.Fatal(result, err)
		}
	}
	for _, options := range []client.ActionsDiagnosticOptions{{AgeHours: -1}, {AgeHours: 721}, {Limit: -1}, {Limit: 21}} {
		result, err := c.ActionsLiveness(t.Context(), options)
		var diagnostic *client.Error
		if !errors.As(err, &diagnostic) || diagnostic.Code != "validation_failed" ||
			!strings.Contains(diagnostic.Action, "1 to 720") || !strings.Contains(diagnostic.Action, "1 to 20") ||
			!strings.Contains(diagnostic.Action, "24 hours and 10 runs") ||
			!reflect.DeepEqual(result, client.ActionsDiagnostic{}) {
			t.Fatal("invalid selectors returned facts", result, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("invalid selectors reached transport", calls.Load())
	}
}

func TestActionsDiagnosticClientRefusesMalformedFacts(t *testing.T) {
	cases := map[string]func(*client.ActionsDiagnostic){
		"project":                   func(v *client.ActionsDiagnostic) { v.ProjectID = "other" },
		"repository":                func(v *client.ActionsDiagnostic) { v.Repository = "owner/repo/other" },
		"repository ID":             func(v *client.ActionsDiagnostic) { v.RepositoryID = 0 },
		"observation":               func(v *client.ActionsDiagnostic) { v.ObservedAt = "bad" },
		"age echo":                  func(v *client.ActionsDiagnostic) { v.AgeHours = 25 },
		"limit echo":                func(v *client.ActionsDiagnostic) { v.Limit = 11 },
		"scan bound":                func(v *client.ActionsDiagnostic) { v.Scanned = 1001 },
		"aged count":                func(v *client.ActionsDiagnostic) { v.Aged = 4 },
		"omission":                  func(v *client.ActionsDiagnostic) { v.Omitted = 0 },
		"capacity":                  func(v *client.ActionsDiagnostic) { v.Capacity = "available" },
		"completeness":              func(v *client.ActionsDiagnostic) { v.Completeness = "complete" },
		"null rows":                 func(v *client.ActionsDiagnostic) { v.Runs = nil },
		"run ID":                    func(v *client.ActionsDiagnostic) { v.Runs[0].ID = 0 },
		"attempt":                   func(v *client.ActionsDiagnostic) { v.Runs[0].RunAttempt = 0 },
		"suite":                     func(v *client.ActionsDiagnostic) { v.Runs[0].CheckSuiteID = 0 },
		"head":                      func(v *client.ActionsDiagnostic) { v.Runs[0].HeadSHA = "short" },
		"event":                     func(v *client.ActionsDiagnostic) { v.Runs[0].Event = "private\ntext" },
		"terminal":                  func(v *client.ActionsDiagnostic) { v.Runs[0].Status = "completed" },
		"fresh alleged aged row":    func(v *client.ActionsDiagnostic) { v.Runs[0].UpdatedAt = v.ObservedAt },
		"future update":             func(v *client.ActionsDiagnostic) { v.Runs[0].UpdatedAt = "2026-11-18T12:00:00Z" },
		"reversed time":             func(v *client.ActionsDiagnostic) { v.Runs[0].CreatedAt = "2026-11-16T12:00:00Z" },
		"duplicate run":             func(v *client.ActionsDiagnostic) { v.Runs = append(v.Runs, v.Runs[0]); v.Omitted = 0 },
		"duplicate workflow number": func(v *client.ActionsDiagnostic) { r := v.Runs[0]; r.ID++; v.Runs = append(v.Runs, r); v.Omitted = 0 },
		"unordered": func(v *client.ActionsDiagnostic) {
			r := v.Runs[0]
			r.ID++
			r.RunNumber++
			r.UpdatedAt = "2026-09-14T13:00:00Z"
			v.Runs = append(v.Runs, r)
			v.Omitted = 0
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			response := actionsClientSample()
			change(&response)
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				calls.Add(1)
				write(w, 200, response)
			}))
			defer server.Close()
			got, err := newClient(t, server).ActionsLiveness(t.Context(), client.ActionsDiagnosticOptions{})
			checkError(t, err, "invalid_response")
			if !reflect.DeepEqual(got, client.ActionsDiagnostic{}) || calls.Load() != 1 {
				t.Fatal("partial facts or retry", got, calls.Load())
			}
		})
	}
	wire, err := json.Marshal(actionsClientSample())
	if err != nil {
		t.Fatal(err)
	}
	valid := string(wire)
	for name, raw := range map[string]string{
		"valid":     valid,
		"truncated": "{",
		"unknown":   `{"extra":true,` + valid[1:],
		"duplicate": `{"project_id":"project-one",` + valid[1:],
		"oversized": strings.Repeat(" ", (8<<10)+1-len(valid)) + valid,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(raw))
			}))
			defer server.Close()
			got, err := newClient(t, server).ActionsLiveness(t.Context(), client.ActionsDiagnosticOptions{})
			if name == "valid" {
				if err != nil || !reflect.DeepEqual(got, actionsClientSample()) {
					t.Fatal("valid control failed", got, err)
				}
				return
			}
			if err == nil || !reflect.DeepEqual(got, client.ActionsDiagnostic{}) {
				t.Fatal("malformed body credited", got, err)
			}
		})
	}
}

func TestActionsDiagnosticClientDoesNotRetryProviderOrGatewayRefusal(t *testing.T) {
	for _, status := range []int{401, 403, 429, 502, 503, 504} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				calls.Add(1)
				write(w, status, map[string]any{
					"request_id": "diagnostic-refusal-1",
					"error":      map[string]string{"code": "actions_diagnostic_unavailable", "message": "sensitive upstream raw detail"},
				})
			}))
			defer server.Close()
			got, err := newClient(t, server).ActionsLiveness(t.Context(), client.ActionsDiagnosticOptions{})
			var failure *client.Error
			if !errors.As(err, &failure) || failure.OutcomeUnknown || calls.Load() != 1 || !reflect.DeepEqual(got, client.ActionsDiagnostic{}) || strings.Contains(failure.Error(), "sensitive upstream") {
				t.Fatal("refusal retried, leaked or became uncertain mutation", got, err, calls.Load())
			}
			if failure.Status != status || failure.Code != "actions_diagnostic_unavailable" || failure.RequestID != "diagnostic-refusal-1" {
				t.Fatalf("expected a validated refusal envelope, got %+v", failure)
			}
			if status == http.StatusServiceUnavailable &&
				(!strings.Contains(failure.Action, "explicitly request one new diagnostic") ||
					!strings.Contains(failure.Action, "No automatic retry was attempted")) {
				t.Fatalf("missing later explicit diagnostic guidance: %q", failure.Action)
			}
		})
	}
}

func TestActionsDiagnosticClientPreservesOnlyBoundedRefusalReasons(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		reason     any
		keep       bool
	}{
		{"unavailable", "actions_diagnostic_unavailable", "provider_unavailable", true},
		{"rate limited", "actions_diagnostic_unavailable", "provider_rate_limited", true},
		{"unauthorized", "actions_diagnostic_unavailable", "provider_unauthorized", true},
		{"not found", "actions_diagnostic_unavailable", "provider_not_found", true},
		{"invalid response", "actions_diagnostic_unavailable", "provider_invalid_response", true},
		{"scan too large", "actions_diagnostic_unavailable", "provider_response_too_large", true},
		{"inventory incomplete", "actions_diagnostic_unavailable", "provider_inventory_incomplete", true},
		{"observation changed", "actions_diagnostic_unavailable", "provider_observation_changed", true},
		{"unknown enum", "actions_diagnostic_unavailable", "provider_private_hint", false},
		{"raw reason", "actions_diagnostic_unavailable", "upstream raw private text", false},
		{"non-string reason", "actions_diagnostic_unavailable", 42, false},
		{"wrong error code", "actions_diagnostic_busy", "provider_inventory_incomplete", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
				write(w, http.StatusServiceUnavailable, map[string]any{
					"request_id": "diagnostic-bounded-1",
					"error": map[string]any{
						"code": tc.code, "message": "upstream raw private text",
						"details": map[string]any{"reason": tc.reason, "provider_message": "upstream raw private text"},
					},
				})
			})
			_, err := newClient(t, s).ActionsLiveness(t.Context(), client.ActionsDiagnosticOptions{})
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Status != http.StatusServiceUnavailable || failure.Code != tc.code {
				t.Fatalf("unexpected diagnostic refusal: %v", err)
			}
			var want any
			if tc.keep {
				want = map[string]any{"reason": tc.reason}
			}
			if !reflect.DeepEqual(failure.Details, want) || strings.Contains(failure.Error(), "upstream raw private text") {
				t.Fatalf("diagnostic details were lost or leaked: %#v", failure.Details)
			}
		})
	}
}

func TestActionsDiagnosticCommandBudgetIncludesIdentity(t *testing.T) {
	if got, want := client.ActionsDiagnosticCommandBudget(), client.ActionsDiagnosticBudget+10*time.Second; got != want {
		t.Fatalf("diagnostic command budget = %v, want %v", got, want)
	}
}
