package mcpadapter

import (
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func wakeLocationTool(name string) bool {
	return name == "worker_wake_location_read" || wakeLocationWrite(name)
}
func wakeLocationWrite(name string) bool {
	return name == "worker_wake_location_claim" || name == "worker_wake_location_clear"
}
func wakeLocationArguments(name string, raw json.RawMessage) (arguments, error) {
	var a arguments
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if len(raw) > 8<<10 {
		return a, invalidArguments()
	}
	switch name {
	case "worker_wake_location_read":
		if strictjson.Decode(raw, &struct{}{}) != nil {
			return a, invalidArguments()
		}
	case "worker_wake_location_clear":
		var in struct {
			Key string `json:"idempotency_key"`
		}
		if strictjson.Decode(raw, &in) != nil || !validKey(in.Key) {
			return a, invalidArguments()
		}
		a.key = in.Key
	case "worker_wake_location_claim":
		var in struct {
			Key    string `json:"idempotency_key"`
			Kind   string `json:"kind"`
			Host   string `json:"host"`
			Target string `json:"target"`
		}
		if strictjson.Decode(raw, &in) != nil || !validKey(in.Key) {
			return a, invalidArguments()
		}
		a.wakeLocation = client.WakeLocationClaim{Kind: in.Kind, Host: in.Host, Target: in.Target}
		if client.ValidateWakeLocationClaim(a.wakeLocation) != nil {
			return a, invalidArguments()
		}
		a.key = in.Key
	default:
		return a, invalidArguments()
	}
	return a, nil
}
func wakeLocationDefinitions() []definition {
	schema := func(properties map[string]any, required ...string) map[string]any {
		v := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
		if len(required) > 0 {
			v["required"] = required
		}
		return v
	}
	key := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	return []definition{
		{"worker_wake_location_read", "Read the bound worker's own Codex chat claim; no inbox or host feed access.", schema(map[string]any{})},
		{"worker_wake_location_clear", "Clear the bound worker's own Codex claim and invalidate later delivery of its old generation.", schema(map[string]any{"idempotency_key": key}, "idempotency_key")},
		{"worker_wake_location_claim", "Enroll the bound worker's own existing Codex chat. Use this host's hostname and the current CODEX_THREAD_ID, never another chat. The newest different claim replaces the old one, and an identical claim does not replay earlier events.", schema(map[string]any{"idempotency_key": key, "kind": map[string]any{"type": "string", "enum": []string{"codex"}}, "host": map[string]any{"type": "string", "minLength": 1, "maxLength": 253}, "target": map[string]any{"type": "string", "minLength": 1, "maxLength": 200}}, "idempotency_key", "kind", "host", "target")},
	}
}
