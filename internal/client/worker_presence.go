package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// WorkerContact is observed client contact, not execution or job progress.
// A missing LastSeenAt means contact is unknown.
type WorkerContact struct {
	WorkerID   string  `json:"worker_id"`
	Attached   bool    `json:"attached"`
	LastSeenAt *string `json:"last_seen_at"`
}

// WorkerPresence contains contact facts for one selected worker. Complete is
// process-wide observation coverage, not proof that an unknown worker is offline.
type WorkerPresence struct {
	ProjectID     string          `json:"project_id"`
	EvaluatedAt   string          `json:"evaluated_at"`
	ObservedSince string          `json:"observed_since"`
	Complete      bool            `json:"complete"`
	Items         []WorkerContact `json:"items"`
}

// WorkerPresence reads one current project worker using the existing presence
// endpoint. It does not select a different acting worker or read wake claims.
func (c *Client) WorkerPresence(ctx context.Context, worker string) (WorkerPresence, error) {
	// Comma delimits the server list, even if URL encoded.
	if !validID(worker) || strings.Contains(worker, ",") {
		return WorkerPresence{}, validation()
	}
	var value WorkerPresence
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("workers", "presence"), url.Values{"worker_ids": {worker}}, true, "", nil, http.StatusOK, false, &value, 4<<10, decodeWorkerPresence); err != nil {
		return WorkerPresence{}, err
	}
	if value.ProjectID != c.identity.ProjectID || !controlTime(value.EvaluatedAt) || !controlTime(value.ObservedSince) ||
		len(value.Items) != 1 || value.Items[0].WorkerID != worker {
		return WorkerPresence{}, invalidResponse()
	}
	item := value.Items[0]
	if item.LastSeenAt == nil && item.Attached || item.LastSeenAt != nil && !controlTime(*item.LastSeenAt) {
		return WorkerPresence{}, invalidResponse()
	}
	return value, nil
}

// Ordinary complete-shape decoding rejects all nulls. Here last_seen_at must
// be present but is explicitly nullable. Pointer fields distinguish missing
// or null required scalar fields from their valid zero values.
func decodeWorkerPresence(data []byte, dst any) error {
	var wire struct {
		ProjectID     *string `json:"project_id"`
		EvaluatedAt   *string `json:"evaluated_at"`
		ObservedSince *string `json:"observed_since"`
		Complete      *bool   `json:"complete"`
		Items         []struct {
			WorkerID   *string         `json:"worker_id"`
			Attached   *bool           `json:"attached"`
			LastSeenAt json.RawMessage `json:"last_seen_at"`
		} `json:"items"`
	}
	if err := strictjson.Decode(data, &wire); err != nil {
		return err
	}
	if wire.ProjectID == nil || wire.EvaluatedAt == nil || wire.ObservedSince == nil || wire.Complete == nil || len(wire.Items) != 1 {
		return strictjson.ErrSyntax
	}
	item := wire.Items[0]
	if item.WorkerID == nil || item.Attached == nil || len(item.LastSeenAt) == 0 {
		return strictjson.ErrSyntax
	}
	var lastSeenAt *string
	if err := json.Unmarshal(item.LastSeenAt, &lastSeenAt); err != nil {
		return strictjson.ErrSyntax
	}
	*dst.(*WorkerPresence) = WorkerPresence{ProjectID: *wire.ProjectID, EvaluatedAt: *wire.EvaluatedAt, ObservedSince: *wire.ObservedSince, Complete: *wire.Complete,
		Items: []WorkerContact{{WorkerID: *item.WorkerID, Attached: *item.Attached, LastSeenAt: lastSeenAt}}}
	return nil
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
