package mcpadapter_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestReviewLaneDiagnosticAndDecisionHistoryBoundMCPRead(t *testing.T) {
	binding := localContext()
	var reads atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			jsonResponse(w, map[string]string{"instance_id": binding.InstanceID})
			return
		}
		reads.Add(1)
		if r.Method != "GET" || r.Header.Get("X-FC-Worker") != binding.WorkerID || r.Header.Get("Idempotency-Key") != "" {
			t.Error("audit tool attempted a mutation or lost its project binding")
		}
		switch r.URL.Path {
		case "/api/v1/projects/project-one/reviews/lanes/cli/diagnostics":
			if r.URL.RawQuery != "" {
				t.Error("diagnostic read added a selector")
			}
			jsonResponse(w, client.ReviewLaneDiagnostic{ProjectID: binding.ProjectID, Channel: "cli", Scope: "retained_source_local_policy", EvaluatedAt: "2026-12-20T09:00:00Z", ConfigurationRevision: 1, SourceReason: "source_unavailable", Candidates: []client.ReviewLaneCandidateDiagnostic{}})
		case "/api/v1/projects/project-one/reviews/lanes/hosted/decisions":
			if r.URL.Query().Get("before") != "42" || r.URL.Query().Get("limit") != "20" {
				t.Error("history cursor lost")
			}
			jsonResponse(w, client.ReviewSelectionDecisionHistory{ProjectID: binding.ProjectID, Channel: "hosted", RetentionDays: 7, MaximumEntries: 256, Items: []client.ReviewSelectionDecision{}})
		default:
			t.Error("unexpected route")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer service.Close()
	binding.ServerURL = service.URL
	session := connect(t, adapter(t, profiles(t, map[string]profile.Context{"selected": binding}, credential(t)), "selected"), "")
	var diagnostic client.ReviewLaneDiagnostic
	decodeResult(t, call(t, session, "review_lane_diagnostic", map[string]any{"channel": "cli"}), &diagnostic)
	var history client.ReviewSelectionDecisionHistory
	decodeResult(t, call(t, session, "review_selection_decision_history", map[string]any{"channel": "hosted", "before": 42, "limit": 20}), &history)
	if diagnostic.SourceComplete || diagnostic.SourceReason != "source_unavailable" || history.Channel != "hosted" || reads.Load() != 2 {
		t.Fatal(diagnostic, history, reads.Load())
	}
}
