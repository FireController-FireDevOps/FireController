package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
)

func TestHealthTestPushFailureWarnsOnlyWhenDeliveryCouldHaveOccurred(t *testing.T) {
	fixture := setupServiceFixture(t)
	project := fixture.project(t, "health-retry-test")
	worker := fixture.worker(t, project, "Builder")
	for _, tc := range []struct {
		name, body, code string
		status           int
		warn, unknown    bool
	}{
		{"unreadable receipt", `{"outcome":`, "invalid_response", http.StatusOK, true, true},
		{"push failed after dispatch", `{"error":{"code":"health_push_failed","message":"The test push could not be delivered."},"request_id":"stub-dispatch"}`, "health_push_failed", http.StatusBadGateway, true, true},
		{"rate limited before dispatch", `{"error":{"code":"rate_limited","message":"A test push was sent within the last minute."},"request_id":"stub-refusal"}`, "rate_limited", http.StatusTooManyRequests, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int64
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/health/test-push") {
					fixture.handler.ServeHTTP(w, r)
					return
				}
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer service.Close()
			path := mutationProfiles(t, fixture, service.URL, map[string][2]string{"builder": {project, worker}})
			code, stdout, stderr := mutationInvoke(t, path, "builder", "health", "test-push", "--key", "health-once")
			var response struct {
				Error struct {
					Code, Action   string
					OutcomeUnknown bool `json:"outcome_unknown"`
				}
			}
			if code != cli.ExitService || stdout != "" || requests.Load() != 1 ||
				json.Unmarshal([]byte(stderr), &response) != nil ||
				response.Error.Code != tc.code || response.Error.OutcomeUnknown != tc.unknown {
				t.Fatalf("unexpected diagnostic: code=%d requests=%d stdout=%s stderr=%s", code, requests.Load(), stdout, stderr)
			}
			warned := strings.Contains(response.Error.Action, "Check the topic") &&
				strings.Contains(response.Error.Action, "same key can send another")
			if warned != tc.warn || tc.warn && strings.Contains(response.Error.Action, "retry with the exact same idempotency key") {
				t.Fatalf("unexpected recovery action: %q", response.Error.Action)
			}
		})
	}
}
