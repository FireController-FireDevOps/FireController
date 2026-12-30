package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestCISuccessNoticeEnrollsOnlyStartedReturnOnStartTargets(t *testing.T) {
	head, base, observed := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("e", 40)
	var bodies []map[string]any
	var keys []string
	refuse := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/projects/project-one/reviews/ci/named-watch" || r.Header.Get("X-FC-Worker") != "worker-one" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies, keys = append(bodies, body), append(keys, r.Header.Get("Idempotency-Key"))
		w.Header().Set("Content-Type", "application/json")
		if refuse {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"named_ci_watch_unproven","message":"No exact current running named CI attempt was proven."},"request_id":"request-one"}`))
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"id":"named_ci_watch_one","expires_at":"2026-12-19T06:00:00Z"}`))
	}))
	defer server.Close()
	c := newClient(t, server)
	job := func(start bool) *client.CIMainJobRequest {
		return &client.CIMainJobRequest{WorkflowID: 9, Name: "Required Smoke", ReturnOnStart: start}
	}
	running := &client.CIMainJobObservation{WorkflowID: 9, Name: "Required Smoke", RunID: 1, RunAttempt: 1, Status: "running"}
	pins := []client.CIWatchTarget{{PullNumber: 1, HeadSHA: head, MainJob: job(true)}, {PullNumber: 2, HeadSHA: head, BaseSHA: base, MainJob: job(false)},
		{PullNumber: 3, HeadSHA: head, BaseSHA: base}, {PullNumber: 4, HeadSHA: head, MainJob: job(true)}}
	out := client.CIWatchOutput{Targets: []client.CIWatchTargetOutput{
		{CIWatchTargetResult: client.CIWatchTargetResult{PullNumber: 1, HeadSHA: head, ObservedBaseSHA: observed, State: "pending", MainJob: running}},
		{CIWatchTargetResult: client.CIWatchTargetResult{PullNumber: 2, HeadSHA: head, BaseSHA: base, State: "pending", MainJob: running}},
		{CIWatchTargetResult: client.CIWatchTargetResult{PullNumber: 3, HeadSHA: head, BaseSHA: base, State: "pending"}},
		{CIWatchTargetResult: client.CIWatchTargetResult{PullNumber: 4, HeadSHA: head, State: "pending", MainJob: running}},
	}}
	c.EnrollCISuccessNotices(t.Context(), pins, &out)
	if len(bodies) != 1 || bodies[0]["notify_on_success"] != true || bodies[0]["pull_number"] != float64(1) || bodies[0]["base_sha"] != observed ||
		bodies[0]["job_name"] != "Required Smoke" || bodies[0]["ttl_seconds"] != float64(client.CISuccessNoticeTTLSeconds) {
		t.Fatalf("only the started return-on-start target with a known base enrolls: %v", bodies)
	}
	if n := out.Targets[0].SuccessNotice; n == nil || n.State != "enrolled" || n.WatchID != "named_ci_watch_one" {
		t.Fatalf("enrolled notice not reported: %+v", n)
	}
	if out.Targets[1].SuccessNotice != nil || out.Targets[2].SuccessNotice != nil {
		t.Fatal("targets without return-on-start must not report a notice")
	}
	if n := out.Targets[3].SuccessNotice; n == nil || n.State != "unavailable" || n.Reason != "comparison_unpinned" {
		t.Fatalf("an unknown base must be reported, not guessed: %+v", n)
	}
	refuse = true
	out.Targets[0].SuccessNotice = nil
	c.EnrollCISuccessNotices(t.Context(), pins, &out)
	if n := out.Targets[0].SuccessNotice; n == nil || n.State != "unavailable" || n.Reason != "named_ci_watch_unproven" || out.Targets[0].State != "pending" {
		t.Fatalf("a refusal must be reported without changing the CI result: %+v", n)
	}
	if len(keys) != 2 || keys[0] != keys[1] || !strings.HasPrefix(keys[0], "ci-success-") {
		t.Fatalf("the same comparison must reuse one idempotency key: %v", keys)
	}
}
