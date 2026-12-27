package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func (c *Client) SpawnWorker(ctx context.Context, key string, request workerspawn.Request) (workerspawn.Receipt, error) {
	var result workerspawn.Receipt
	if field, missing := request.MissingSettings(); missing != "" {
		return result, fail("validation_failed", missing, "Add "+field+" and send the request again. No request was sent.", http.StatusBadRequest)
	}
	if !validMutationKey(key) || !request.Valid() {
		return result, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("workers", "spawn"), key, request, http.StatusOK, &result); err != nil {
		var refusal *Error
		if errors.As(err, &refusal) && refusal.Code == "job_not_active" {
			refusal.Message = "The selected job is not active."
			refusal.Action = "Choose an active job and use its current revision."
		}
		return workerspawn.Receipt{}, err
	}
	if !validWorkerSpawnReceipt(request, result) {
		return workerspawn.Receipt{}, unknownMutation("invalid_response", "The launch receipt was invalid; retain the original request and key.", http.StatusOK)
	}
	return result, nil
}

func validWorkerSpawnReceipt(request workerspawn.Request, result workerspawn.Receipt) bool {
	if !validID(result.LaunchID) || !validID(result.WorkerID) || !validID(result.JobID) ||
		request.JobID != "" && result.JobID != request.JobID ||
		result.Host != strings.ToLower(request.Host) || result.Kind != request.Kind ||
		result.ChatID != "" && !workerspawn.Token(result.ChatID, 128) ||
		!workerspawn.StartedSettings(result.StartedModel, result.StartedEffort) {
		return false
	}
	switch result.State {
	case "pending", "claimed":
		return result.Reason == "" && result.ChatID == ""
	case "started":
		return result.Reason == "" && result.ChatID != ""
	case "failed":
		switch result.Reason {
		case "directory_unavailable", workerspawn.ProjectCheckoutMissing, "worker_or_job_unavailable", "instance_changed", "host_unavailable":
			return result.ChatID == ""
		case workerspawn.SettingsMismatch:
			return true
		}
	case "unknown":
		return result.Reason == "launch_unconfirmed" || result.Reason == "result_unreported" && result.ChatID == ""
	}
	return false
}

// NextWorkerLaunch waits only for a pending ID for the named host.
func (c *Client) NextWorkerLaunch(ctx context.Context, host string) (string, error) {
	var result struct {
		LaunchID string `json:"launch_id"`
	}
	if !workerspawn.Token(host, 253) {
		return "", validation()
	}
	err := c.requestBoundedOptions(ctx, http.MethodGet, c.projectPath("wake", "launches", "next"),
		url.Values{"host": {host}}, true, "", nil, 200, false, &result, 4096, decodeResponse, &sourceWaitOptions{seconds: workerspawn.HostWaitSeconds, workerLaunch: true})
	if err != nil {
		return "", err
	}
	if result.LaunchID != "" && !workerspawn.Token(result.LaunchID, 128) {
		return "", invalidResponse()
	}
	return result.LaunchID, nil
}

// workerLaunchRouterRefusal identifies the two native router fallbacks after
// the response envelope and not_found code have already been validated.
func workerLaunchRouterRefusal(data []byte) bool {
	var response serviceFailure
	if json.Unmarshal(data, &response) != nil {
		return false
	}
	switch response.Error.Message {
	case "This browser resource is unavailable.", "This API capability is unavailable.":
		return true
	}
	return false
}

func workerLaunchRouteUnavailable() error {
	return fail("unsupported_operation", "The service does not expose the worker launch queue.", "Upgrade the FireController server to a release with worker spawning.", http.StatusNotFound)
}

func (c *Client) ClaimWorkerLaunch(ctx context.Context, id, host, key string) (workerspawn.Claim, error) {
	return c.claimWorkerLaunch(ctx, id, host, key, false)
}

func (c *Client) ClaimVerifiedWorkerLaunch(ctx context.Context, id, host, key string) (workerspawn.Claim, error) {
	return c.claimWorkerLaunch(ctx, id, host, key, true)
}

func (c *Client) claimWorkerLaunch(ctx context.Context, id, host, key string, verified bool) (workerspawn.Claim, error) {
	var result workerspawn.Claim
	if !workerspawn.Token(id, 128) || !workerspawn.Token(host, 253) || !workerspawn.Token(key, 128) {
		return result, mutationValidation()
	}
	request := struct {
		Host string `json:"host"`
	}{host}
	operation := "claim"
	if verified {
		operation = "claim-verified"
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("wake", "launches", id, operation), key, request, http.StatusOK, &result); err != nil {
		return workerspawn.Claim{}, err
	}
	if result.Launch != nil && (!result.Launch.Valid() || result.Launch.Host != strings.ToLower(host) ||
		(verified && (result.Assignment == nil || !result.Assignment.Valid())) || (!verified && result.Assignment != nil)) ||
		result.Launch == nil && result.Assignment != nil {
		return workerspawn.Claim{}, unknownMutation("invalid_response", "The launch claim receipt was invalid; retain the original request and key.", http.StatusOK)
	}
	return result, nil
}

// ClaimExistingWorkerLaunch atomically takes a new manual launch on an existing
// active assignment without queueing any launch for the automatic host helper.
func (c *Client) ClaimExistingWorkerLaunch(ctx context.Context, id, key string, req workerspawn.ExistingLaunch) (workerspawn.Assignment, error) {
	var out workerspawn.Assignment
	if !workerspawn.Token(id, 128) || !workerspawn.Token(key, 128) || !req.Valid() {
		return out, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("wake", "launches", id, "claim-existing"), key, req, http.StatusOK, &out); err != nil {
		return workerspawn.Assignment{}, err
	}
	if out != req.Assignment {
		return workerspawn.Assignment{}, unknownMutation("invalid_response", "The manual launch receipt did not match the requested assignment.", http.StatusOK)
	}
	return out, nil
}

// RegisterWorkerLaunchWake records the exact newly created chat before task handoff.
// It cannot replace a worker's current wake destination.
func (c *Client) RegisterWorkerLaunchWake(ctx context.Context, id, key string, req workerspawn.WakeRegistration, expected workerspawn.Assignment, kind string) (WakeLocation, error) {
	var out WakeLocation
	if !workerspawn.Token(id, 128) || !workerspawn.Token(key, 128) || !req.Valid() || !expected.Valid() ||
		req.ExpectedJobRevision != expected.Revision || (kind != "codex" && kind != "claude") {
		return out, mutationValidation()
	}
	// Omitted generation is a legacy server or a retained historical receipt.
	// A present field must be strictly positive; null is rejected by decodeResponse.
	var wire struct {
		ClaimGeneration *int64 `json:"claim_generation,omitempty"`
		WorkerID        string `json:"worker_id"`
		Revision        int64  `json:"revision"`
		Kind            string `json:"kind,omitempty"`
		Host            string `json:"host,omitempty"`
		Target          string `json:"target,omitempty"`
		ClaimedAt       string `json:"claimed_at,omitempty"`
		HostWake        bool   `json:"host_wake,omitempty"`
	}
	body, err := json.Marshal(req)
	if err != nil {
		return WakeLocation{}, mutationValidation()
	}
	if err := c.requestWithCapabilities(ctx, http.MethodPost, c.projectPath("wake", "launches", id, "register-wake"), nil, true, key, body, http.StatusOK, true, &wire, maxResponseBytes, decodeResponse, nil, requestTimeout, readFacts{wakeLaunchGeneration: true}); err != nil {
		return WakeLocation{}, err
	}
	out = WakeLocation{WorkerID: wire.WorkerID, Revision: wire.Revision, Kind: wire.Kind,
		Host: wire.Host, Target: wire.Target, ClaimedAt: wire.ClaimedAt, HostWake: wire.HostWake}
	if wire.ClaimGeneration != nil {
		out.ClaimGeneration = *wire.ClaimGeneration
	}
	if out.WorkerID != expected.WorkerID || out.Kind != kind || out.Host != strings.ToLower(req.Host) || out.Target != req.ChatID || out.Revision != 1 || !out.HostWake ||
		wire.ClaimGeneration != nil && out.ClaimGeneration <= 0 {
		return WakeLocation{}, unknownMutation("invalid_response", "The wake registration receipt was invalid; retain the original request and key.", http.StatusOK)
	}
	return out, nil
}

func (c *Client) FinishWorkerLaunch(ctx context.Context, id, key string, result workerspawn.Finish) error {
	if !workerspawn.Token(id, 128) || !workerspawn.Token(key, 128) || !result.Valid() {
		return mutationValidation()
	}
	return c.mutate(ctx, http.MethodPost, c.projectPath("wake", "launches", id, "finish"), key, result, http.StatusOK, &struct{}{})
}

// WorkerStartupReceipt confirms a caller's own wake-claimed launch.
func (c *Client) WorkerStartupReceipt(ctx context.Context, key, launchID string) (JobReceipt, error) {
	if !validMutationKey(key) || !validID(launchID) {
		return JobReceipt{}, mutationValidation()
	}
	var result JobReceipt
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("workers", "launches", launchID, "startup-receipt"), key, struct{}{}, http.StatusOK, &result); err != nil {
		return JobReceipt{}, err
	}
	if result.ID != launchID || result.Revision != 1 || result.Outcome != "updated" && result.Outcome != "unchanged" {
		return JobReceipt{}, unknownMutation("invalid_response", "The startup receipt was invalid; retain the original request and key.", http.StatusOK)
	}
	return result, nil
}
