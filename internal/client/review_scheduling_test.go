package client_test

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"

	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestReviewSchedulingClientRejectsMalformedWireAndKeepsUnknownMutationsSingleShot(t *testing.T) {
	var response atomic.Value
	response.Store(`{"project_id":"project-one","revision":0,"automatic_hosted":false,"paused_pulls":[]}`)
	var calls atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" {
			body, _ := io.ReadAll(r.Body)
			want := `{"expected_revision":0,"automatic_hosted":true}`
			if strings.Contains(r.URL.Path, "/pulls/2/") {
				want = `{"expected_revision":0,"paused":true}`
			}
			if r.Header.Get("Idempotency-Key") != "original-scheduling-key" || r.Header.Get("X-FC-Worker") != "worker-one" || r.Header.Get("X-FC-Instance") != "instance-one" || string(body) != want {
				t.Error("mutation lost original key/body/binding")
			}
		}
		_, _ = io.WriteString(w, response.Load().(string))
	}))
	defer service.Close()
	c := newClient(t, service)
	defaultProject := map[string]any{"project_id": "project-one", "revision": 0, "automatic_hosted": false, "paused_pulls": []any{}}
	validPaused := map[string]any{"project_id": "project-one", "pull_number": 2, "revision": 1, "paused": true, "reason": "Fixing", "actor_id": "actor-one", "updated_at": "2026-11-01T00:00:00Z"}
	// Exhausted stored revisions remain readable; only another increment is
	// invalid. Keep the largest legitimate native int64 exact on the wire.
	maxProject := map[string]any{}
	for key, value := range defaultProject {
		maxProject[key] = value
	}
	maxProject["revision"], maxProject["updated_at"] = int64(math.MaxInt64), "2026-11-01T00:00:00Z"
	encoded, _ := json.Marshal(maxProject)
	response.Store(string(encoded))
	projectAtLimit, err := c.ReviewScheduling(t.Context())
	if err != nil || projectAtLimit.Revision != math.MaxInt64 {
		t.Fatal("exhausted project revision became unreadable", projectAtLimit, err)
	}
	maxPull := map[string]any{}
	for key, value := range validPaused {
		maxPull[key] = value
	}
	maxPull["revision"] = int64(math.MaxInt64)
	encoded, _ = json.Marshal(maxPull)
	response.Store(string(encoded))
	pullAtLimit, err := c.ReviewPullScheduling(t.Context(), 2)
	if err != nil || pullAtLimit.Revision != math.MaxInt64 {
		t.Fatal("exhausted PR revision became unreadable", pullAtLimit, err)
	}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"project-binding", func(v map[string]any) { v["project_id"] = "another-project" }},
		{"missing-paused-array", func(v map[string]any) { delete(v, "paused_pulls") }},
		{"null-paused-array", func(v map[string]any) { v["paused_pulls"] = nil }},
		{"duplicate-paused", func(v map[string]any) { v["paused_pulls"] = []any{validPaused, validPaused} }},
		{"default-enabled", func(v map[string]any) { v["automatic_hosted"] = true }},
		{"default-dated", func(v map[string]any) { v["updated_at"] = "2026-11-01T00:00:00Z" }},
		{"negative-revision", func(v map[string]any) { v["revision"] = -1 }},
		{"fractional-revision", func(v map[string]any) { v["revision"] = 1.5 }},
		{"bad-date", func(v map[string]any) { v["revision"] = 1; v["updated_at"] = "PRIVATE_INVALID_DATE" }},
		{"zero-date", func(v map[string]any) { v["revision"] = 1; v["updated_at"] = "0001-01-01T00:00:00Z" }},
		{"oversized-date", func(v map[string]any) {
			v["revision"] = 1
			v["updated_at"] = "2026-11-01T00:00:00." + strings.Repeat("1", 50) + "Z"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := map[string]any{}
			for k, x := range defaultProject {
				v[k] = x
			}
			tc.change(v)
			b, _ := json.Marshal(v)
			response.Store(string(b))
			_, err := c.ReviewScheduling(t.Context())
			checkError(t, err, "invalid_response", "PRIVATE_INVALID_DATE")
		})
	}
	for _, tc := range []struct{ name, timestamp string }{
		{"offset", "2026-11-01T05:30:00+05:30"},
		{"redundant-precision", "2026-11-01T00:00:00.000000000Z"},
	} {
		t.Run("project-valid-date-"+tc.name, func(t *testing.T) {
			v := map[string]any{}
			for k, x := range defaultProject {
				v[k] = x
			}
			v["revision"], v["updated_at"] = 1, tc.timestamp
			b, _ := json.Marshal(v)
			response.Store(string(b))
			if _, err := c.ReviewScheduling(t.Context()); err != nil {
				t.Fatalf("valid RFC3339Nano timestamp %q was rejected: %v", tc.timestamp, err)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"project-binding", func(v map[string]any) { v["project_id"] = "another-project" }},
		{"pull-binding", func(v map[string]any) { v["pull_number"] = 4 }},
		{"default-paused", func(v map[string]any) { v["revision"] = 0 }},
		{"missing-actor", func(v map[string]any) { delete(v, "actor_id") }},
		{"unpaused-reason", func(v map[string]any) { v["paused"] = false }},
		{"bad-date", func(v map[string]any) { v["updated_at"] = "PRIVATE_INVALID_DATE" }},
		{"zero-date", func(v map[string]any) { v["updated_at"] = "0001-01-01T00:00:00Z" }},
	} {
		t.Run("pull-"+tc.name, func(t *testing.T) {
			v := map[string]any{}
			for k, x := range validPaused {
				v[k] = x
			}
			tc.change(v)
			b, _ := json.Marshal(v)
			response.Store(string(b))
			_, err := c.ReviewPullScheduling(t.Context(), 2)
			checkError(t, err, "invalid_response")
		})
	}
	for _, tc := range []struct{ name, timestamp string }{
		{"offset", "2026-11-01T05:30:00+05:30"},
		{"redundant-precision", "2026-11-01T00:00:00.000000000Z"},
	} {
		t.Run("pull-valid-date-"+tc.name, func(t *testing.T) {
			v := map[string]any{}
			for k, x := range validPaused {
				v[k] = x
			}
			v["updated_at"] = tc.timestamp
			b, _ := json.Marshal(v)
			response.Store(string(b))
			if _, err := c.ReviewPullScheduling(t.Context(), 2); err != nil {
				t.Fatalf("valid RFC3339Nano timestamp %q was rejected: %v", tc.timestamp, err)
			}
		})
	}
	{
		response.Store(`{"id":"4","state":"pull_scheduling_updated","revision":1}`)
		before := calls.Load()
		_, err := c.ConfigureReviewPullScheduling(t.Context(), "original-scheduling-key", 2, client.ConfigureReviewPullSchedulingRequest{Paused: true})
		checkError(t, err, "invalid_response")
		var unknown *client.Error
		if !errors.As(err, &unknown) || !unknown.OutcomeUnknown || calls.Load() != before+1 {
			t.Fatal("invalid mutation receipt lost uncertainty or retried", err)
		}
	}
}

func TestReviewSchedulingClientLocalValidationNeedsNoConnection(t *testing.T) {
	c := &client.Client{}
	for _, invoke := range []func() error{
		func() error { _, err := c.ReviewPullScheduling(t.Context(), 0); return err },
		func() error {
			_, err := c.ConfigureReviewPullScheduling(t.Context(), "key", 2147483648, client.ConfigureReviewPullSchedulingRequest{})
			return err
		},
		func() error {
			_, err := c.ConfigureReviewPullScheduling(t.Context(), "key", 2, client.ConfigureReviewPullSchedulingRequest{ExpectedRevision: -1})
			return err
		},
		func() error {
			_, err := c.ConfigureReviewPullScheduling(t.Context(), "key", 2, client.ConfigureReviewPullSchedulingRequest{ExpectedRevision: math.MaxInt64})
			return err
		},
		func() error {
			_, err := c.ConfigureReviewPullScheduling(t.Context(), "key", 2, client.ConfigureReviewPullSchedulingRequest{Reason: "line\nbreak"})
			return err
		},
		func() error {
			_, err := c.ConfigureReviewPullScheduling(t.Context(), "key", 2, client.ConfigureReviewPullSchedulingRequest{Reason: strings.Repeat("a", 257)})
			return err
		},
		func() error {
			_, err := c.ConfigureReviewPullScheduling(t.Context(), "key", 2, client.ConfigureReviewPullSchedulingRequest{Reason: string([]byte{255})})
			return err
		},
	} {
		if err := invoke(); err == nil {
			t.Fatal("invalid local input reached the unconfigured connection")
		}
	}
}

func TestSchedulingOptionalCLIReadContract(t *testing.T) {
	var response string
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, response)
	}))
	defer service.Close()
	c := newClient(t, service)
	for _, tc := range []struct {
		body           string
		valid, enabled bool
	}{
		{`{"project_id":"project-one","revision":0,"automatic_hosted":false,"paused_pulls":[]}`, true, false},
		{`{"project_id":"project-one","revision":0,"automatic_hosted":false,"automatic_cli":true,"paused_pulls":[]}`, false, false},
		{`{"project_id":"project-one","revision":0,"automatic_hosted":false,"automatic_cli":null,"paused_pulls":[]}`, false, false},
		{`{"project_id":"project-one","revision":1,"automatic_hosted":false,"automatic_cli":true,"paused_pulls":[],"updated_at":"2026-11-01T00:00:00Z"}`, false, false},
		{`{"project_id":"project-one","revision":1,"automatic_hosted":false,"automatic_cli":true,"paused_pulls":[],"updated_at":"2026-11-01T00:00:00Z","authorizing_worker_id":"worker-one"}`, true, true},
	} {
		response = tc.body
		value, err := c.ReviewScheduling(t.Context())
		if (err == nil) != tc.valid || tc.valid && value.AutomaticCLI != tc.enabled {
			t.Fatalf("wrong scheduling validation: %+v %v", value, err)
		}
	}
}
