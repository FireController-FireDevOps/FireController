package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func TestWorkerLaunchRejectsDecodedSensitiveReceiptsWithoutReturningContent(t *testing.T) {
	req := workerspawn.Request{
		WorkerType: "temporary", Name: "worker", RoleBrief: "role fixture", JobID: "job_fixture", ExpectedRevision: 1,
		Host: "host", Kind: "codex", Model: "fixture-model", Effort: "high",
	}
	receipt := workerspawn.Receipt{
		LaunchID: "worker_launch_fixture", WorkerID: "worker_fixture", JobID: req.JobID,
		Host: req.Host, Kind: req.Kind, State: "pending",
	}
	badReceipt := receipt
	badReceipt.LaunchID = testToken
	failedReceipt, unknownReceipt := receipt, receipt
	failedReceipt.State, failedReceipt.Reason = "failed", "host_unavailable"
	unknownReceipt.State, unknownReceipt.Reason = "unknown", "launch_unconfirmed"
	badFailedReceipt, badUnknownReceipt := failedReceipt, unknownReceipt
	badFailedReceipt.LaunchID, badUnknownReceipt.LaunchID = testToken, testToken
	launch := req.Launch("fixture job message")
	badLaunch := launch
	badLaunch.Message = testToken
	assignment := workerspawn.Assignment{WorkerID: receipt.WorkerID, JobID: req.JobID, Revision: 1}
	badAssignment := assignment
	badAssignment.WorkerID = testToken

	for _, tc := range []struct {
		name                 string
		call                 func(*client.Client) (any, error)
		good, rejected, zero any
	}{
		{"spawn", func(c *client.Client) (any, error) {
			return c.SpawnWorker(t.Context(), "key", req)
		}, receipt, badReceipt, workerspawn.Receipt{}},
		{"spawn-business-failure", func(c *client.Client) (any, error) {
			return c.SpawnWorker(t.Context(), "key", req)
		}, failedReceipt, badFailedReceipt, workerspawn.Receipt{}},
		{"spawn-business-unknown", func(c *client.Client) (any, error) {
			return c.SpawnWorker(t.Context(), "key", req)
		}, unknownReceipt, badUnknownReceipt, workerspawn.Receipt{}},
		{"claim", func(c *client.Client) (any, error) {
			return c.ClaimWorkerLaunch(t.Context(), receipt.LaunchID, req.Host, "key")
		}, workerspawn.Claim{Launch: &launch}, workerspawn.Claim{Launch: &badLaunch}, workerspawn.Claim{}},
		{"verified-claim", func(c *client.Client) (any, error) {
			return c.ClaimVerifiedWorkerLaunch(t.Context(), receipt.LaunchID, req.Host, "key")
		}, workerspawn.Claim{Launch: &launch, Assignment: &assignment}, workerspawn.Claim{Launch: &badLaunch, Assignment: &assignment}, workerspawn.Claim{}},
		{"existing-claim", func(c *client.Client) (any, error) {
			return c.ClaimExistingWorkerLaunch(t.Context(), receipt.LaunchID, "key",
				workerspawn.ExistingLaunch{Host: req.Host, Assignment: assignment})
		}, assignment, badAssignment, workerspawn.Assignment{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, response := range []struct {
				name     string
				value    any
				rejected bool
			}{
				{"valid", tc.good, false},
				{"sensitive", tc.rejected, true},
			} {
				t.Run(response.name, func(t *testing.T) {
					var posts atomic.Int32
					service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/api/v1/instance" {
							handshake(w)
							return
						}
						posts.Add(1)
						if r.Method != http.MethodPost || r.Header.Get("Idempotency-Key") != "key" {
							t.Error("expected one explicit-key mutation")
						}
						write(w, http.StatusOK, response.value)
					}))
					defer service.Close()
					got, err := tc.call(newClient(t, service))
					if posts.Load() != 1 {
						t.Fatal("receipt handling must not retry or issue another mutation")
					}
					if !response.rejected {
						if err != nil || !reflect.DeepEqual(got, response.value) {
							t.Fatal("valid launch receipt was not returned")
						}
						return
					}
					checkError(t, err, "invalid_response")
					var failure *client.Error
					if !errors.As(err, &failure) || !failure.OutcomeUnknown || failure.Status != http.StatusOK {
						t.Fatal("rejected receipt must preserve the mutation's unknown outcome")
					}
					if !reflect.DeepEqual(got, tc.zero) {
						t.Fatal("rejected receipt content escaped despite the transport error")
					}
				})
			}
		})
	}
}
