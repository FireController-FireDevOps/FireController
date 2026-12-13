package client

import (
	"context"
	"math"
	"net/http"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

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
		if !strings.HasPrefix(descriptor.Key, settingsmodel.Prefix) || !ValidOperatorVariableValue(descriptor.Key) || seen[descriptor.Key] {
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

func (c *Client) SetSetting(ctx context.Context, idempotencyKey, key string, request settingsmodel.SetRequest) (OperatorVariableReceipt, error) {
	return c.writeSetting(ctx, idempotencyKey, key, request.Scope, request.ExpectedRevision, &request.Value)
}

func (c *Client) ResetSetting(ctx context.Context, idempotencyKey, key string, request settingsmodel.ResetRequest) (OperatorVariableReceipt, error) {
	return c.writeSetting(ctx, idempotencyKey, key, request.Scope, request.ExpectedRevision, nil)
}

func (c *Client) SettingHistory(ctx context.Context, key, scope string, options PageOptions) (Page[OperatorVariableRevision], error) {
	desc, ok := settingsmodel.Lookup(key)
	if !ok || !desc.ValidScope(scope) {
		return Page[OperatorVariableRevision]{}, validation()
	}
	return c.variableHistory(ctx, "settings", key, scope, options, desc.ValidValue)
}

func (c *Client) writeSetting(ctx context.Context, idempotencyKey, key, scope string, expectedRevision *int64, value *string) (OperatorVariableReceipt, error) {
	desc, ok := settingsmodel.Lookup(key)
	if !ok || !validMutationKey(idempotencyKey) || !desc.ValidScope(scope) || value != nil && !desc.ValidValue(*value) ||
		expectedRevision == nil || *expectedRevision < 0 || *expectedRevision == math.MaxInt64 {
		return OperatorVariableReceipt{}, mutationValidation()
	}
	request := SetOperatorVariableRequest{Scope: scope, Value: value, ExpectedRevision: expectedRevision}
	var result OperatorVariableReceipt
	if err := c.mutate(ctx, http.MethodPut, c.projectPath("settings", key), idempotencyKey, request, http.StatusOK, &result); err != nil {
		return OperatorVariableReceipt{}, err
	}
	rev := *expectedRevision
	if result.Key != key || result.Scope != scope || (result.Outcome != "updated" || result.Revision != rev+1) &&
		(result.Outcome != "unchanged" || result.Revision != rev || rev == 0 && value != nil) {
		return OperatorVariableReceipt{}, unknownMutation("invalid_response", "The service returned an invalid setting receipt; its outcome is unknown.", http.StatusOK)
	}
	return result, nil
}
