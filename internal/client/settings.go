package client

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"math"
	"net/http"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/opvarsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// SettingReceipt reports one setting write.
type SettingReceipt struct {
	Key      string `json:"key"`
	Scope    string `json:"scope"`
	Revision int64  `json:"revision"`
	Outcome  string `json:"outcome"`
}

// SettingRevision is one retained revision; Set is false after a reset.
type SettingRevision struct {
	Revision  int64  `json:"revision"`
	Set       bool   `json:"set"`
	Value     string `json:"value,omitempty"`
	ActorID   string `json:"actor_id"`
	CreatedAt string `json:"created_at"`
}

// writeSettingRequest writes one scope. A nil Value resets it.
type writeSettingRequest struct {
	Scope            string  `json:"scope"`
	Value            *string `json:"value"`
	ExpectedRevision *int64  `json:"expected_revision,omitempty"`
}

// ValidSettingValue exposes the shared value bound for local validation.
func ValidSettingValue(value string) bool { return opvarsmodel.ValidValue(value) }

// NewWriteKey returns a fresh idempotency key for a new logical write.
// After an uncertain outcome, retry with the original key and request,
// including its expected revision, to recover the original receipt.
func NewWriteKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "write-" + hex.EncodeToString(b[:]), nil
}

func (c *Client) Settings(ctx context.Context) (settingsmodel.Catalog, error) {
	var result settingsmodel.Catalog
	if err := c.get(ctx, c.projectPath("settings"), nil, true, &result); err != nil {
		return settingsmodel.Catalog{}, err
	}
	if result.Settings == nil || len(result.Settings) > 100 {
		return settingsmodel.Catalog{}, invalidResponse()
	}
	seen := make(map[string]bool, len(result.Settings))
	for _, descriptor := range result.Settings {
		if !strings.HasPrefix(descriptor.Key, settingsmodel.Prefix) || !ValidSettingValue(descriptor.Key) || seen[descriptor.Key] {
			return settingsmodel.Catalog{}, invalidResponse()
		}
		seen[descriptor.Key] = true
	}
	return result, nil
}

func (c *Client) Setting(ctx context.Context, key string) (settingsmodel.Detail, error) {
	desc, ok := settingsmodel.Lookup(key)
	if !ok {
		return settingsmodel.Detail{}, validation()
	}
	var result settingsmodel.Detail
	if err := c.get(ctx, c.projectPath("settings", key), nil, true, &result); err != nil {
		return settingsmodel.Detail{}, err
	}
	validState := func(state settingsmodel.ScopeValue) bool {
		return state.Revision >= 0 && state.Value == "" || state.Revision > 0 && desc.ValidValue(state.Value)
	}
	if result.Descriptor.Key != key || !desc.ValidValue(result.Value) || result.Scope != "default" && !desc.ValidScope(result.Scope) ||
		!validState(result.Instance) || !validState(result.Project) {
		return settingsmodel.Detail{}, invalidResponse()
	}
	return result, nil
}

func (c *Client) SetSetting(ctx context.Context, idempotencyKey, key string, request settingsmodel.SetRequest) (SettingReceipt, error) {
	return c.writeSetting(ctx, idempotencyKey, key, request.Scope, request.ExpectedRevision, &request.Value)
}

func (c *Client) ResetSetting(ctx context.Context, idempotencyKey, key string, request settingsmodel.ResetRequest) (SettingReceipt, error) {
	return c.writeSetting(ctx, idempotencyKey, key, request.Scope, request.ExpectedRevision, nil)
}

func (c *Client) SettingHistory(ctx context.Context, key, scope string, options PageOptions) (Page[SettingRevision], error) {
	desc, ok := settingsmodel.Lookup(key)
	if !ok || !desc.ValidScope(scope) {
		return Page[SettingRevision]{}, validation()
	}
	options, q, err := projectMapPage(options)
	if err != nil {
		return Page[SettingRevision]{}, err
	}
	q.Set("scope", scope)
	var result Page[SettingRevision]
	if err = c.get(ctx, c.projectPath("settings", key, "history"), q, true, &result); err != nil {
		return Page[SettingRevision]{}, err
	}
	if !validPage(result, options) || result.Cursor != "" && !validOpaqueCursor(result.Cursor) {
		return Page[SettingRevision]{}, invalidResponse()
	}
	var previous int64
	for _, item := range result.Items {
		if item.Revision < 1 || !validID(item.ActorID) || !validJobProgressTime(item.CreatedAt) ||
			item.Set && !desc.ValidValue(item.Value) || !item.Set && item.Value != "" || previous != 0 && item.Revision >= previous {
			return Page[SettingRevision]{}, invalidResponse()
		}
		previous = item.Revision
	}
	return result, nil
}

func (c *Client) writeSetting(ctx context.Context, idempotencyKey, key, scope string, expectedRevision *int64, value *string) (SettingReceipt, error) {
	desc, ok := settingsmodel.Lookup(key)
	if !ok || !validMutationKey(idempotencyKey) || !desc.ValidScope(scope) || value != nil && !desc.ValidValue(*value) ||
		expectedRevision == nil || *expectedRevision < 0 || *expectedRevision == math.MaxInt64 {
		return SettingReceipt{}, mutationValidation()
	}
	request := writeSettingRequest{Scope: scope, Value: value, ExpectedRevision: expectedRevision}
	var result SettingReceipt
	if err := c.mutate(ctx, http.MethodPut, c.projectPath("settings", key), idempotencyKey, request, http.StatusOK, &result); err != nil {
		return SettingReceipt{}, err
	}
	rev := *expectedRevision
	if result.Key != key || result.Scope != scope || (result.Outcome != "updated" || result.Revision != rev+1) &&
		(result.Outcome != "unchanged" || result.Revision != rev || rev == 0 && value != nil) {
		return SettingReceipt{}, unknownMutation("invalid_response", "The service returned an invalid setting receipt; its outcome is unknown.", http.StatusOK)
	}
	return result, nil
}
