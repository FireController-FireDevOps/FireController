package mcpadapter

import (
	"encoding/json"
	"math"

	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func settingArguments(name string, data json.RawMessage) (arguments, error) {
	var in struct {
		Key            string `json:"key"`
		Scope          string `json:"scope"`
		Value          string `json:"value"`
		Revision       *int64 `json:"expected_revision"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if strictjson.Decode(data, &in) != nil {
		return arguments{}, invalidArguments()
	}
	desc, ok := settingsmodel.Lookup(in.Key)
	if !ok {
		return arguments{}, invalidArguments()
	}
	if name == "setting_read" {
		var read struct {
			Key string `json:"key"`
		}
		if strictjson.Decode(data, &read) != nil {
			return arguments{}, invalidArguments()
		}
		return arguments{id: read.Key}, nil
	}
	if !desc.ValidScope(in.Scope) || !desc.ValidValue(in.Value) || in.Revision == nil ||
		*in.Revision < 0 || *in.Revision == math.MaxInt64 || !validKey(in.IdempotencyKey) {
		return arguments{}, invalidArguments()
	}
	return arguments{id: in.Key, key: in.IdempotencyKey, setting: settingsmodel.SetRequest{Scope: in.Scope, Value: in.Value, ExpectedRevision: in.Revision}}, nil
}

func settingDefinitions() []definition {
	key := map[string]any{"type": "string", "description": "Registered setting key: settings.review.auto_restack or settings.wake.routine_interval_seconds.WORKER_ID."}
	return []definition{
		{"setting_read", "Read a typed operator setting's effective value, allowed values and current revisions for both scopes. No provider work.",
			map[string]any{"type": "object", "additionalProperties": false, "required": []string{"key"}, "properties": map[string]any{"key": key}}},
		{"setting_set", "Set a live operator setting. Requires administrator permission for the selected scope, its current revision and an explicit idempotency key.",
			map[string]any{"type": "object", "additionalProperties": false, "required": []string{"key", "scope", "value", "expected_revision", "idempotency_key"}, "properties": map[string]any{
				"key":               key,
				"scope":             map[string]any{"type": "string", "enum": []string{"instance", "project"}},
				"value":             map[string]any{"type": "string", "description": "Use on or off for auto-restack (instance off vetoes project on), or 0–86400 seconds for a routine wake interval in project scope."},
				"expected_revision": map[string]any{"type": "integer", "minimum": 0, "description": "Use 0 if this scope has no stored setting."},
				"idempotency_key":   map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Reuse this exact key and request after an unknown outcome."},
			}}},
	}
}
