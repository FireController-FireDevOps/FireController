package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func TestWorkerLaunchWakeGenerationValidWhenProvided(t *testing.T) {
	req := workerspawn.WakeRegistration{
		Host: "host", Claim: "claim_fixture", ChatID: "01a1fb81-dc7a-7f33-bdee-000000000009", ExpectedJobRevision: 2,
	}
	assignment := workerspawn.Assignment{WorkerID: "worker_fixture", JobID: "job_fixture", Revision: 2}
	for _, tc := range []struct {
		name       string
		generation int64
		omit       bool
		null       bool
	}{
		{"missing", 0, true, false}, {"null", 0, false, true}, {"zero", 0, false, false}, {"negative", -1, false, false}, {"positive", 17, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				posts.Add(1)
				if r.Header.Get(workerspawn.WakeClaimGenerationHeader) != "1" {
					t.Error("generation capability missing")
				}
				body := map[string]any{
					"worker_id": assignment.WorkerID, "revision": 1,
					"kind": "codex", "host": req.Host, "target": req.ChatID, "host_wake": true,
				}
				if tc.null {
					body["claim_generation"] = nil
				} else if !tc.omit {
					body["claim_generation"] = tc.generation
				}
				write(w, http.StatusOK, body)
			}))
			defer service.Close()
			got, err := newClient(t, service).RegisterWorkerLaunchWake(t.Context(), "worker_launch_fixture", "key", req, assignment, "codex")
			if posts.Load() != 1 {
				t.Fatalf("expected one POST, got %d", posts.Load())
			}
			if tc.generation > 0 || tc.omit {
				if err != nil || got.ClaimGeneration != tc.generation || got.Target != req.ChatID || !got.HostWake {
					t.Fatal("valid positive claim generation refused")
				}
				return
			}
			var failure *client.Error
			if got != (client.WakeLaunchReceipt{}) || !errors.As(err, &failure) || failure.Code != "invalid_response" ||
				!failure.OutcomeUnknown || failure.Status != http.StatusOK {
				t.Fatal("invalid generation must return zero receipt and unknown outcome")
			}
		})
	}
}
