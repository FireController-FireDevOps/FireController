package client

import (
	"bufio"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// WakeLocationClaim identifies this bound worker's own Codex chat.
type WakeLocationClaim struct {
	Kind   string `json:"kind"`
	Host   string `json:"host"`
	Target string `json:"target"`
}
type WakeLocation struct {
	ClaimGeneration int64 `json:"claim_generation,omitempty"`
	WakeLocationClaim
	WorkerID  string `json:"worker_id"`
	Revision  int64  `json:"revision"`
	ClaimedAt string `json:"claimed_at"`
	HostWake  bool   `json:"host_wake"`
}

// The server flattens the claim and omits empty claim fields. The strict
// decoder requires each response field to be declared explicitly.
type wakeLocationWire struct {
	ClaimGeneration int64  `json:"claim_generation,omitempty"`
	WorkerID        string `json:"worker_id"`
	Revision        int64  `json:"revision"`
	Kind            string `json:"kind,omitempty"`
	Host            string `json:"host,omitempty"`
	Target          string `json:"target,omitempty"`
	ClaimedAt       string `json:"claimed_at,omitempty"`
	HostWake        bool   `json:"host_wake,omitempty"`
}

func decodeWakeLocation(data []byte, dst any) error {
	var wire wakeLocationWire
	if err := decodeResponse(data, &wire); err != nil {
		return err
	}
	value := WakeLocation{
		WakeLocationClaim: WakeLocationClaim{Kind: wire.Kind, Host: wire.Host, Target: wire.Target},
		ClaimGeneration:   wire.ClaimGeneration,
		WorkerID:          wire.WorkerID, Revision: wire.Revision, ClaimedAt: wire.ClaimedAt, HostWake: wire.HostWake,
	}
	// This is an owner maintenance read; a retained location can predate
	// today's destination rules, but it must never advertise host approval.
	if value.Revision < 0 || value.ClaimGeneration < 0 ||
		value.Kind == "codex" && (!wakeToken(value.Host, 253) || !wakeToken(value.Target, 200)) ||
		value.HostWake && ValidateWakeLocationClaim(value.WakeLocationClaim) != nil {
		return invalidResponse()
	}
	*dst.(*WakeLocation) = value
	return nil
}

type WakeLocationReceipt struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Outcome  string `json:"outcome"`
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

func ValidateWakeLocationClaim(req WakeLocationClaim) error {
	if req.Kind != "codex" || !wakeToken(req.Host, 253) || !wakeToken(req.Target, 200) || strings.HasPrefix(req.Target, "-") {
		return mutationValidation()
	}
	return nil
}
func (c *Client) wakeLocationPath() []string {
	return c.projectPath("workers", c.identity.WorkerID, "wake-location")
}

func (c *Client) OwnWakeLocation(ctx context.Context) (WakeLocation, error) {
	var value WakeLocation
	if err := c.requestBounded(ctx, http.MethodGet, c.wakeLocationPath(), nil, true, "", nil, 200, false, &value, 8<<10, decodeWakeLocation); err != nil {
		return WakeLocation{}, err
	}
	if value.WorkerID != c.identity.WorkerID {
		return WakeLocation{}, invalidResponse()
	}
	return value, nil
}
func (c *Client) ClaimOwnWakeLocation(ctx context.Context, key string, req WakeLocationClaim) (WakeLocationReceipt, error) {
	var value WakeLocationReceipt
	if !validMutationKey(key) || ValidateWakeLocationClaim(req) != nil {
		return value, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPut, c.wakeLocationPath(), key, req, 200, &value); err != nil {
		return value, err
	}
	if value.ID != c.identity.WorkerID || value.Revision < 1 || value.Outcome != "updated" && value.Outcome != "unchanged" {
		return WakeLocationReceipt{}, unknownMutation("invalid_response", "The service returned an invalid wake-location receipt; its outcome is unknown.", http.StatusOK)
	}
	return value, nil
}
func (c *Client) ClearOwnWakeLocation(ctx context.Context, key string) (WakeLocationReceipt, error) {
	var value WakeLocationReceipt
	if !validMutationKey(key) {
		return value, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodDelete, c.wakeLocationPath(), key, struct{}{}, 200, &value); err != nil {
		return value, err
	}
	if value.ID != c.identity.WorkerID || value.Outcome != "cleared" && value.Outcome != "unchanged" {
		return WakeLocationReceipt{}, unknownMutation("invalid_response", "The service returned an invalid wake-location receipt; its outcome is unknown.", http.StatusOK)
	}
	return value, nil
}

type HostWakeClaim struct {
	WorkerID        string `json:"worker_id"`
	Kind            string `json:"kind"`
	Target          string `json:"target"`
	ClaimGeneration int64  `json:"claim_generation"`
}
type HostWakeAttentionItem struct {
	JobID string `json:"job_id,omitempty"`
	HostWakeClaim
	Sequence  int64  `json:"sequence"`
	EventType string `json:"event_type"`
}
type HostWakeAttentionPage struct {
	Items      []HostWakeAttentionItem `json:"items"`
	NextCursor string                  `json:"next_cursor"`
	HasMore    bool                    `json:"has_more"`
}

type hostWakeAttentionItemWire struct {
	JobID           string `json:"job_id,omitempty"`
	WorkerID        string `json:"worker_id"`
	Kind            string `json:"kind"`
	Target          string `json:"target"`
	ClaimGeneration int64  `json:"claim_generation"`
	Sequence        int64  `json:"sequence"`
	EventType       string `json:"event_type"`
}

type hostWakeAttentionPageWire struct {
	Items      []hostWakeAttentionItemWire `json:"items"`
	NextCursor string                      `json:"next_cursor"`
	HasMore    bool                        `json:"has_more"`
}

func decodeHostWakeAttention(data []byte, dst any) error {
	var wire hostWakeAttentionPageWire
	if err := decodeResponse(data, &wire); err != nil {
		return err
	}
	page := HostWakeAttentionPage{NextCursor: wire.NextCursor, HasMore: wire.HasMore}
	if wire.Items != nil {
		page.Items = make([]HostWakeAttentionItem, len(wire.Items))
	}
	for i, item := range wire.Items {
		page.Items[i] = HostWakeAttentionItem{
			HostWakeClaim: HostWakeClaim{WorkerID: item.WorkerID, Kind: item.Kind, Target: item.Target, ClaimGeneration: item.ClaimGeneration},
			Sequence:      item.Sequence, EventType: item.EventType, JobID: item.JobID,
		}
	}
	*dst.(*HostWakeAttentionPage) = page
	return nil
}

func (c *Client) validHostWakeClaim(host string, v HostWakeClaim) bool {
	return v.ClaimGeneration > 0 && coreIDForHostWake(v.WorkerID) && ValidateWakeLocationClaim(WakeLocationClaim{v.Kind, host, v.Target}) == nil && !c.hasSensitive(&v)
}

func coreIDForHostWake(v string) bool {
	return v != "" && len(v) <= 128 && !strings.ContainsAny(v, "/\\%?# \t\r\n")
}

// isHostWakeBoundedRead restricts gateway status preservation to the
// two bounded reads used by the host wake follower.
func isHostWakeBoundedRead(segments []string) bool {
	return len(segments) >= 6 && segments[0] == "api" && segments[1] == "v1" && segments[2] == "projects" && segments[4] == "wake" &&
		(len(segments) == 6 && segments[5] == "attention" || len(segments) == 7 && segments[5] == "claims")
}

func (c *Client) HostWakeHead(ctx context.Context, host string) (string, error) {
	var page HostWakeAttentionPage
	if !wakeToken(host, 253) {
		return "", validation()
	}
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("wake", "attention"), url.Values{"host": {host}, "limit": {"1"}}, true, "", nil, 200, false, &page, 8<<10, decodeHostWakeAttention); err != nil {
		return "", err
	}
	if page.Items == nil || len(page.Items) != 0 || page.HasMore || !validOpaqueCursor(page.NextCursor) || c.hasSensitive(&page) {
		return "", invalidResponse()
	}
	return page.NextCursor, nil
}
func (c *Client) RevalidateHostWake(ctx context.Context, host, worker string, generation, sequence int64) (HostWakeClaim, error) {
	var v HostWakeClaim
	if !wakeToken(host, 253) || !coreIDForHostWake(worker) || generation < 1 || sequence <= generation {
		return v, validation()
	}
	q := url.Values{"host": {host}, "generation": {strconv.FormatInt(generation, 10)}, "sequence": {strconv.FormatInt(sequence, 10)}}
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("wake", "claims", worker), q, true, "", nil, 200, false, &v, 8<<10, decodeResponse); err != nil {
		return v, err
	}
	if v.WorkerID != worker || v.ClaimGeneration != generation || !c.validHostWakeClaim(host, v) {
		return HostWakeClaim{}, invalidResponse()
	}
	return v, nil
}

func (c *Client) hostWakeStreamError(data []byte, status int) *Error {
	failure, valid := c.serviceError(data, status)
	if status != 0 {
		// The transport status remains authoritative even when a gateway
		// sends no usable service envelope.
		failure.Status = status
	}
	if valid && failure.Code == "resync_required" {
		if status == 0 {
			failure.Status = http.StatusConflict
		}
		failure.Action = "Call HostWakeHead for the same host, then resume the host wake stream from its cursor."
	}
	return failure
}

// StreamHostWake reads one bounded transport of manager-only attention. The
// caller persists only a cursor for which the callback's work is durable.
func (c *Client) StreamHostWake(ctx context.Context, host, cursor string, deliver func(HostWakeAttentionPage) error) error {
	return c.StreamHostWakeObserved(ctx, host, cursor, deliver, nil)
}

// StreamHostWakeObserved reports only complete authenticated stream keepalives
// or valid attention pages, without changing cursor delivery semantics.
func (c *Client) StreamHostWakeObserved(ctx context.Context, host, cursor string, deliver func(HostWakeAttentionPage) error, observed func()) error {
	if !wakeToken(host, 253) || !validOpaqueCursor(cursor) || deliver == nil {
		return validation()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	u := *c.base
	escaped := strings.TrimRight(u.EscapedPath(), "/")
	for _, segment := range c.projectPath("wake", "attention", "stream") {
		escaped += "/" + url.PathEscape(segment)
	}
	u.Path, _ = url.PathUnescape(escaped)
	u.RawPath = escaped
	u.RawQuery = url.Values{"host": {host}, "cursor": {cursor}, "limit": {"50"}}.Encode()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return validation()
	}
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("X-FC-Instance", c.identity.InstanceID)
	c.setBearerHeaders(r)
	c.setScopeHeaders(r)
	transport := c.transport.Clone()
	defer transport.CloseIdleConnections()
	httpClient := *c.http
	httpClient.Timeout = 0
	httpClient.Transport = transport
	res, err := httpClient.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return messageWaitConnectionFailure("The host wake connection failed.")
	}
	defer res.Body.Close()
	media, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != 200 {
		body, e := io.ReadAll(io.LimitReader(res.Body, (64<<10)+1))
		if e != nil || len(body) > 64<<10 || media != "application/json" {
			if cause := requestContextError(ctx, e); cause != nil {
				failure := contextError(cause)
				failure.Status = res.StatusCode
				return failure
			}
			return c.hostWakeStreamError(nil, res.StatusCode)
		}
		return c.hostWakeStreamError(body, res.StatusCode)
	}
	if err != nil || media != "text/event-stream" || res.Header.Get("Content-Encoding") != "" {
		return invalidResponse()
	}
	rd := messageWaitReader{reader: bufio.NewReader(res.Body), reconnectAtWireBudget: true, onKeepalive: observed}
	var sequence int64
	for {
		frame, e := rd.next()
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(e, errMessageWaitWireBudget) {
				return fail("host_wake_stream_budget_spent", "The host wake connection reached its byte budget.", "Reconnect from the last durable wake cursor.", 0)
			}
			if errors.Is(e, io.EOF) {
				return messageWaitConnectionFailure("The host wake connection ended.")
			}
			return e
		}
		if frame.event == "error" && frame.id == "" {
			return c.hostWakeStreamError([]byte(frame.data), 0)
		}
		var p HostWakeAttentionPage
		if frame.event != "host-wake" || decodeHostWakeAttention([]byte(frame.data), &p) != nil || p.Items == nil || len(p.Items) > 50 || !validOpaqueCursor(p.NextCursor) || p.NextCursor != frame.id || p.HasMore && len(p.Items) == 0 || c.hasSensitive(&p) {
			return invalidResponse()
		}
		for _, item := range p.Items {
			if !c.validHostWakeClaim(host, item.HostWakeClaim) || item.Sequence <= sequence || item.Sequence <= item.ClaimGeneration || !validHostWakeJobIdentity(item) {
				return invalidResponse()
			}
			sequence = item.Sequence
		}
		if observed != nil {
			observed()
		}
		if e = deliver(p); e != nil {
			return e
		}
	}
}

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

// validateHelperClaim is local only and mirrors the service rule.
func validateHelperClaim(c WakeLocationClaim) error {
	if c.Kind == "codex" {
		return ValidateWakeLocationClaim(c)
	}
	switch c.Kind {
	case "claude":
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

func (c *Client) WakeLocation(ctx context.Context, selectedWorker ...string) (WakeLocation, error) {
	worker, err := c.selectedWorker(selectedWorker)
	if err != nil {
		return WakeLocation{}, err
	}
	var value WakeLocation
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("workers", worker, "wake-location"), nil, true, "", nil, http.StatusOK, false, &value, 4<<10, decodeWakeLocation); err != nil {
		return WakeLocation{}, err
	}
	if value.WorkerID != worker || value.Revision < 0 || value.HostWake && value.Kind == "routine" || value.Revision > 0 && validateHelperClaim(WakeLocationClaim{Kind: value.Kind, Host: value.Host, Target: value.Target}) != nil {
		return WakeLocation{}, invalidResponse()
	}
	return value, nil
}

// ReportMissingWakeChat says that a worker's claimed chat does not exist on the
// claimed host, so its coordinator can have it claim again. lastTarget is the
// chat that still gets its wakes, if any.
func (c *Client) ReportMissingWakeChat(ctx context.Context, key, worker string, claim WakeLocationClaim, lastTarget string) error {
	if worker == "" {
		worker = c.identity.WorkerID
	}
	if !validMutationKey(key) || !validID(worker) || claim.Kind == "routine" || validateHelperClaim(claim) != nil || lastTarget != "" && !wakeToken(lastTarget, 200) {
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
