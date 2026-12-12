package client

import (
	"context"
	"math"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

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
		return state.Revision == 0 && state.Value == "" || state.Revision > 0 && desc.ValidValue(state.Value)
	}
	if result.Descriptor.Key != key || !desc.ValidValue(result.Value) || result.Scope != "default" && !desc.ValidScope(result.Scope) ||
		!validState(result.Instance) || !validState(result.Project) {
		return settingsmodel.Detail{}, invalidResponse()
	}
	return result, nil
}

func (c *Client) SetSetting(ctx context.Context, idempotencyKey, key string, request settingsmodel.SetRequest) (OperatorVariableReceipt, error) {
	desc, ok := settingsmodel.Lookup(key)
	if !ok || !validMutationKey(idempotencyKey) || !desc.ValidScope(request.Scope) || !desc.ValidValue(request.Value) ||
		request.ExpectedRevision == nil || *request.ExpectedRevision < 0 || *request.ExpectedRevision == math.MaxInt64 {
		return OperatorVariableReceipt{}, mutationValidation()
	}
	var result OperatorVariableReceipt
	if err := c.mutate(ctx, http.MethodPut, c.projectPath("settings", key), idempotencyKey, request, http.StatusOK, &result); err != nil {
		return OperatorVariableReceipt{}, err
	}
	rev := *request.ExpectedRevision
	if result.Key != key || result.Scope != request.Scope || (result.Outcome != "updated" || result.Revision != rev+1) &&
		(result.Outcome != "unchanged" || result.Revision != rev || rev == 0) {
		return OperatorVariableReceipt{}, unknownMutation("invalid_response", "The service returned an invalid setting receipt; its outcome is unknown.", http.StatusOK)
	}
	return result, nil
}
