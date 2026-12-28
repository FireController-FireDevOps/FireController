package mcpadapter

import (
	"context"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// Actions selectors use JSON Schema integers (e.g. 2.0 or 2e0).
// Normalize their number lexemes exactly before the typed strict decoder.
func actionsIntegerArguments(raw json.RawMessage, target any) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || len(raw) > 4096 || strictjson.Validate(raw) != nil || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, invalidArguments()
	}
	for key, field := range fields {
		normalized, err := normalizeIntegerArgument(field)
		if err != nil {
			return nil, err
		}
		fields[key] = normalized
	}
	normalized, err := json.Marshal(fields)
	if err != nil || strictjson.Decode(normalized, target) != nil {
		return nil, invalidArguments()
	}
	return fields, nil
}

// normalizeIntegerArgument expects a lexeme from already validated strict JSON.
func normalizeIntegerArgument(field json.RawMessage) (json.RawMessage, error) {
	value := strings.TrimSpace(string(field))
	if value == "" || value[0] != '-' && (value[0] < '0' || value[0] > '9') {
		return nil, invalidArguments()
	}
	// Bound decimal expansion before exact rational parsing.
	if i := strings.IndexAny(value, "eE"); i >= 0 {
		// Zero needs no expansion, regardless of its exponent.
		if strings.Trim(value[:i], "-.0") == "" {
			return json.RawMessage("0"), nil
		}
		exponent, err := strconv.ParseInt(value[i+1:], 10, 32)
		if err != nil || exponent < -8192 || exponent > 8192 {
			return nil, invalidArguments()
		}
	}
	exact, ok := new(big.Rat).SetString(value)
	if !ok || !exact.IsInt() || !exact.Num().IsInt64() {
		return nil, invalidArguments()
	}
	return json.RawMessage(exact.Num().String()), nil
}

// toolDispatchContext is used before service bootstrap so Actions diagnostics
// retain their full read budget after establishing the authenticated client.
func toolDispatchContext(parent context.Context, connector *connectorRequest, tool string, timeout time.Duration) (context.Context, context.CancelFunc, time.Duration) {
	if actionsReadTool(tool) {
		timeout = max(timeout, client.ActionsDiagnosticCommandBudget())
	}
	timeout = max(timeout, 15*time.Second)
	// Setup and reads share the original request clock. Reserve the final
	// credential check and response write even after slow project selection.
	if connector != nil {
		if end, ok := connector.lifetime.Deadline(); ok {
			timeout = min(timeout, time.Until(end)-remoteAuthBudget-remoteWriteBudget)
		}
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	return ctx, cancel, timeout
}

func actionsDiagnosticArguments(raw json.RawMessage) (arguments, error) {
	var args arguments
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	fields, err := actionsIntegerArguments(raw, &args.actionsDiagnostic)
	if err != nil {
		return args, err
	}
	for key := range fields {
		if key == "age_hours" && args.actionsDiagnostic.AgeHours == 0 || key == "limit" && args.actionsDiagnostic.Limit == 0 {
			return args, invalidArguments()
		}
	}
	if client.ValidateActionsDiagnosticOptions(args.actionsDiagnostic) != nil {
		return args, invalidArguments()
	}
	return args, nil
}
func actionsDiagnosticDefinition() definition {
	return definition{"actions_liveness_read", "Read the age of recent Actions updates. This bounded read-only diagnostic covers the bound project repository, including obsolete heads. Uses existing source workers and at most 10 GETs in 15 seconds per scan; no automatic retry or recurring scan. Returns compact oldest aged rows with complete run/attempt/head identity and omitted counts. Non-atomic buckets cannot prove no runs exist; age is not death/no-progress, capacity is unknown. No cancellation, restart, review, required-CI verdict or recovery authority. See docs/provider-observations.md.", map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"age_hours": map[string]any{"type": "integer", "minimum": 1, "maximum": 720}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 20}}}}
}
