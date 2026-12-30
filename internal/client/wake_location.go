package client

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

// WakeLocation is where a worker's agent last said it lives, read by a local
// wake helper. Revision 0 means no claim yet.
type WakeLocation struct {
	WorkerID  string `json:"worker_id"`
	Revision  int64  `json:"revision"`
	Kind      string `json:"kind,omitempty"`
	Host      string `json:"host,omitempty"`
	Target    string `json:"target,omitempty"`
	ClaimedAt string `json:"claimed_at,omitempty"`
	HostWake  bool   `json:"host_wake,omitempty"`
}

// WakeLocationClaim names a Codex or Claude Code chat on a machine, or a
// claude.ai routine (kind "routine", target trig_..., no host).
type WakeLocationClaim struct {
	Kind     string `json:"kind"`
	Host     string `json:"host"`
	Target   string `json:"target"`
	HostWake bool   `json:"host_wake,omitempty"`
}

func wakeToken(value string, max int) bool {
	if value == "" || len(value) > max {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-:", r)) {
			return false
		}
	}
	return true
}

// ValidateWakeLocationClaim is local only and mirrors the service rule.
func ValidateWakeLocationClaim(c WakeLocationClaim) error {
	if c.HostWake && c.Kind != "codex" {
		return mutationValidation()
	}
	switch c.Kind {
	case "codex", "claude":
		if wakeToken(c.Host, 253) && wakeToken(c.Target, 200) {
			return nil
		}
	case "routine":
		if c.Host == "" && strings.HasPrefix(c.Target, "trig_") && wakeToken(c.Target, 200) {
			return nil
		}
	}
	return mutationValidation()
}

// WorkerContact says whether a worker has an agent connected now, and when
// FireController last heard from it. The service remembers this for a short
// time only, so a missing LastSeenAt means not heard from lately.
type WorkerContact struct {
	WorkerID   string  `json:"worker_id"`
	Attached   bool    `json:"attached"`
	LastSeenAt *string `json:"last_seen_at"`
}

// WorkerPresence carries the contact facts of the workers asked for.
type WorkerPresence struct {
	ProjectID     string          `json:"project_id"`
	EvaluatedAt   string          `json:"evaluated_at"`
	ObservedSince string          `json:"observed_since"`
	Complete      bool            `json:"complete"`
	Items         []WorkerContact `json:"items"`
}

// WorkerReach answers whether a worker can be woken and whether its agent is
// connected now.
type WorkerReach struct {
	WakeLocation
	Contact *WorkerContact `json:"contact,omitempty"`
	// ContactError replaces Contact when only the connection couldn't be checked.
	ContactError string `json:"contact_error,omitempty"`
}

// WorkerReach reads the wake location and the contact facts the website shows.
func (c *Client) WorkerReach(ctx context.Context, selectedWorker ...string) (WorkerReach, error) {
	location, err := c.WakeLocation(ctx, selectedWorker...)
	if err != nil {
		return WorkerReach{}, err
	}
	presence, err := c.WorkerPresence(ctx, location.WorkerID)
	if err != nil && ctx.Err() != nil {
		return WorkerReach{}, err
	}
	if err != nil {
		return WorkerReach{WakeLocation: location, ContactError: contactFailure(err)}, nil
	}
	return WorkerReach{WakeLocation: location, Contact: &presence.Items[0]}, nil
}

func (c *Client) WorkerPresence(ctx context.Context, worker string) (WorkerPresence, error) {
	if !validID(worker) {
		return WorkerPresence{}, validation()
	}
	var value WorkerPresence
	// last_seen_at is null for a worker not heard from, which the shared
	// decoder refuses; the checks below cover the shape.
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("workers", "presence"), url.Values{"worker_ids": {worker}}, true, "", nil, http.StatusOK, false, &value, 4<<10, strictjson.Decode); err != nil {
		return WorkerPresence{}, err
	}
	if value.ProjectID != c.identity.ProjectID || !controlTime(value.EvaluatedAt) || !controlTime(value.ObservedSince) ||
		len(value.Items) != 1 || value.Items[0].WorkerID != worker || value.Items[0].LastSeenAt != nil && !controlTime(*value.Items[0].LastSeenAt) {
		return WorkerPresence{}, invalidResponse()
	}
	return value, nil
}

func (c *Client) wakeLocationPath(worker string) []string {
	return c.projectPath("workers", worker, "wake-location")
}

func (c *Client) WakeLocation(ctx context.Context, selectedWorker ...string) (WakeLocation, error) {
	worker, err := c.selectedWorker(selectedWorker)
	if err != nil {
		return WakeLocation{}, err
	}
	var value WakeLocation
	if err := c.requestBounded(ctx, http.MethodGet, c.wakeLocationPath(worker), nil, true, "", nil, http.StatusOK, false, &value, 4<<10, decodeResponse); err != nil {
		return WakeLocation{}, err
	}
	if value.WorkerID != worker || value.Revision < 0 || value.HostWake && value.Kind == "routine" || value.Revision > 0 && ValidateWakeLocationClaim(WakeLocationClaim{Kind: value.Kind, Host: value.Host, Target: value.Target}) != nil {
		return WakeLocation{}, invalidResponse()
	}
	return value, nil
}

// ClaimWakeLocation records where the worker's agent lives now. The newest
// claim wins; repeating the current claim is "unchanged".
func (c *Client) ClaimWakeLocation(ctx context.Context, key string, claim WakeLocationClaim, selectedWorker ...string) (WorkerPauseReceipt, error) {
	worker, err := c.selectedWorker(selectedWorker)
	if err != nil {
		return WorkerPauseReceipt{}, err
	}
	if !validMutationKey(key) {
		return WorkerPauseReceipt{}, mutationValidation()
	}
	if problem := workerspawn.WakeTargetProblem(claim.Kind, claim.Target); problem != "" {
		return WorkerPauseReceipt{}, fail("validation_failed", problem, "Claim again with that value. No request was sent.", http.StatusBadRequest)
	}
	if err := ValidateWakeLocationClaim(claim); err != nil {
		return WorkerPauseReceipt{}, err
	}
	var value WorkerPauseReceipt
	if err := c.mutate(ctx, http.MethodPut, c.wakeLocationPath(worker), key, claim, http.StatusOK, &value); err != nil {
		return WorkerPauseReceipt{}, err
	}
	if value.ID != worker || value.Revision < 1 || value.Outcome != "updated" && value.Outcome != "unchanged" {
		return WorkerPauseReceipt{}, unknownMutation("invalid_response", "The service returned an invalid wake-location receipt; its outcome is unknown.", http.StatusOK)
	}
	return value, nil
}

// ReportMissingWakeChat says that a worker's claimed chat does not exist on the
// claimed host, so its coordinator can have it claim again. lastTarget names a
// successful fallback for this attempt only, if any.
func (c *Client) ReportMissingWakeChat(ctx context.Context, key, worker string, claim WakeLocationClaim, lastTarget string) error {
	if worker == "" {
		worker = c.identity.WorkerID
	}
	if !validMutationKey(key) || !validID(worker) || claim.Kind == "routine" || ValidateWakeLocationClaim(claim) != nil || lastTarget != "" && !wakeToken(lastTarget, 200) {
		return mutationValidation()
	}
	body := map[string]string{"kind": claim.Kind, "host": claim.Host, "target": claim.Target}
	if lastTarget != "" {
		body["last_target"] = lastTarget
	}
	var value WorkerPauseReceipt
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("workers", worker, "wake-location", "missing"), key, body, http.StatusOK, &value); err != nil {
		return err
	}
	if value.ID != worker || value.Outcome != "reported" && value.Outcome != "unchanged" {
		return unknownMutation("invalid_response", "The service returned an invalid missing-chat receipt; its outcome is unknown.", http.StatusOK)
	}
	return nil
}

// HostWakeClaim is a body-free chat target enrolled for one host.
type HostWakeClaim struct {
	WorkerID        string `json:"worker_id"`
	Kind            string `json:"kind"`
	Target          string `json:"target"`
	ClaimGeneration int64  `json:"claim_generation"`
}

// Keep the wire fields explicit: the strict client decoder verifies exact
// declared JSON fields and does not expand anonymous embedded structs.
type HostWakeAttentionItem struct {
	WorkerID        string `json:"worker_id"`
	Kind            string `json:"kind"`
	Target          string `json:"target"`
	ClaimGeneration int64  `json:"claim_generation"`
	Sequence        int64  `json:"sequence"`
	EventType       string `json:"event_type"`
	JobID           string `json:"job_id,omitempty"`
}

type HostWakeAttentionPage struct {
	Items      []HostWakeAttentionItem `json:"items"`
	NextCursor string                  `json:"next_cursor"`
	HasMore    bool                    `json:"has_more"`
}

// HostWakeAttention reads manager-authorized, explicitly enrolled Codex
// attention for one host. The initial call records the head, not a backlog.
func (c *Client) HostWakeAttention(ctx context.Context, host, cursor string, limit int) (HostWakeAttentionPage, error) {
	if !wakeToken(host, 253) || len(cursor) > 4096 || limit < 1 || limit > 100 {
		return HostWakeAttentionPage{}, mutationValidation()
	}
	query := url.Values{"host": {host}, "limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	var page HostWakeAttentionPage
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("wake", "attention"), query, true, "", nil, http.StatusOK, false, &page, 96<<10, decodeResponse); err != nil {
		return HostWakeAttentionPage{}, err
	}
	if page.Items == nil || page.NextCursor == "" || len(page.NextCursor) > 4096 || len(page.Items) > limit || page.HasMore && len(page.Items) != limit ||
		cursor == "" && (len(page.Items) != 0 || page.HasMore) {
		return HostWakeAttentionPage{}, invalidResponse()
	}
	var last int64
	for _, item := range page.Items {
		if !validHostWakeClaim(HostWakeClaim{WorkerID: item.WorkerID, Kind: item.Kind, Target: item.Target, ClaimGeneration: item.ClaimGeneration}) || item.Sequence <= max(last, item.ClaimGeneration) ||
			!validHostWakeJobIdentity(item) {
			return HostWakeAttentionPage{}, invalidResponse()
		}
		last = item.Sequence
	}
	return page, nil
}

// Old servers omit job IDs. No non-job event may carry one.
func validHostWakeJobIdentity(item HostWakeAttentionItem) bool {
	switch item.EventType {
	case "message.sent", "worker.pause_requested", "worker.resumed":
		return item.JobID == ""
	case "job.ready":
		return item.JobID == "" || validID(item.JobID)
	default:
		return false
	}
}

// RevalidateHostWake checks that the exact enrolled claim is still active
// before queuing any local delivery.
func (c *Client) RevalidateHostWake(ctx context.Context, host, worker string, generation int64) (HostWakeClaim, error) {
	if !wakeToken(host, 253) || !validID(worker) || generation < 1 {
		return HostWakeClaim{}, mutationValidation()
	}
	query := url.Values{"host": {host}, "generation": {strconv.FormatInt(generation, 10)}}
	var claim HostWakeClaim
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("wake", "claims", worker), query, true, "", nil, http.StatusOK, false, &claim, 8<<10, decodeResponse); err != nil {
		return HostWakeClaim{}, err
	}
	if !validHostWakeClaim(claim) || claim.WorkerID != worker || claim.ClaimGeneration != generation {
		return HostWakeClaim{}, invalidResponse()
	}
	return claim, nil
}

func validHostWakeClaim(claim HostWakeClaim) bool {
	return validID(claim.WorkerID) && (claim.Kind == "codex" || claim.Kind == "claude") && wakeToken(claim.Target, 200) && !strings.HasPrefix(claim.Target, "-") && claim.ClaimGeneration > 0
}

// Do not expose service payloads or transport diagnostics in a reach summary.
func contactFailure(err error) string {
	var failure *Error
	if errors.As(err, &failure) {
		switch {
		case transientIdentityFailure(failure):
			return "Couldn't check whether an agent is connected now. Read it again to retry."
		case failure.Status == 401 || failure.Status == 403:
			return "Access to the agent's connection status was denied."
		case failure.Code == "invalid_response":
			return "The service returned an invalid connection status. Check client and server compatibility."
		case failure.Code == "validation_failed":
			return "The worker identifier for the connection check is invalid."
		}
	}
	return "Couldn't check whether an agent is connected now."
}
