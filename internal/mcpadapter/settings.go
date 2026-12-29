package mcpadapter

import (
	"encoding/json"
	"math"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func settingWrite(name string) bool { return name == "setting_set" || name == "setting_reset" }

func settingArguments(name string, data json.RawMessage) (arguments, error) {
	switch name {
	case "setting_list":
		if strictjson.Decode(data, &struct{}{}) != nil {
			return arguments{}, invalidArguments()
		}
		return arguments{}, nil
	case "setting_read":
		var in struct {
			Key           string `json:"key"`
			TargetProject string `json:"target_project,omitempty"`
		}
		if strictjson.Decode(data, &in) != nil || in.TargetProject != "" && !validID(in.TargetProject) {
			return arguments{}, invalidArguments()
		}
		if _, ok := settingsmodel.Lookup(in.Key); !ok {
			return arguments{}, invalidArguments()
		}
		return arguments{id: in.Key, settingProject: in.TargetProject}, nil
	case "setting_history":
		var in struct {
			Key    string `json:"key"`
			Scope  string `json:"scope"`
			Limit  *int   `json:"limit,omitempty"`
			Cursor string `json:"cursor,omitempty"`
		}
		if strictjson.Decode(data, &in) != nil {
			return arguments{}, invalidArguments()
		}
		desc, ok := settingsmodel.Lookup(in.Key)
		if !ok || !desc.ValidScope(in.Scope) || in.Limit != nil && (*in.Limit < 1 || *in.Limit > 100) ||
			in.Cursor != "" && !validEventCursor(in.Cursor) {
			return arguments{}, invalidArguments()
		}
		args := arguments{id: in.Key, setting: settingsmodel.SetRequest{Scope: in.Scope}, limit: 25, cursor: in.Cursor}
		if in.Limit != nil {
			args.limit = *in.Limit
		}
		return args, nil
	case "setting_set", "setting_reset":
		var in struct {
			Key            string          `json:"key"`
			Scope          string          `json:"scope"`
			Value          json.RawMessage `json:"value,omitempty"`
			Revision       *int64          `json:"expected_revision"`
			IdempotencyKey string          `json:"idempotency_key"`
			TargetProject  string          `json:"target_project,omitempty"`
		}
		if strictjson.Decode(data, &in) != nil || in.TargetProject != "" && !validID(in.TargetProject) {
			return arguments{}, invalidArguments()
		}
		desc, ok := settingsmodel.Lookup(in.Key)
		if !ok || !desc.ValidScope(in.Scope) || in.Revision == nil ||
			*in.Revision < 0 || *in.Revision == math.MaxInt64 || !validKey(in.IdempotencyKey) {
			return arguments{}, invalidArguments()
		}
		var value string
		if name == "setting_set" {
			var explicit *string
			if json.Unmarshal(in.Value, &explicit) != nil || explicit == nil || !desc.ValidValue(*explicit) {
				return arguments{}, invalidArguments()
			}
			value = *explicit
		} else if len(in.Value) != 0 {
			return arguments{}, invalidArguments()
		}
		return arguments{id: in.Key, key: in.IdempotencyKey, settingProject: in.TargetProject, setting: settingsmodel.SetRequest{Scope: in.Scope, Value: value, ExpectedRevision: in.Revision}}, nil
	default:
		return arguments{}, invalidArguments()
	}
}

func settingDefinitions() []definition {
	target := map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Optional: another project this credential manages, addressed without an acting worker."}
	key := map[string]any{"type": "string", "description": "Registered setting key. Discover shared keys with setting_list. For a worker's routine wake interval, use settings.wake.routine_interval_seconds.WORKER_ID."}
	scope := map[string]any{"type": "string", "enum": []string{"instance", "project"}}
	schema := func(properties map[string]any, required ...string) map[string]any {
		result := map[string]any{"type": "object", "additionalProperties": false, "properties": properties}
		if len(required) > 0 {
			result["required"] = required
		}
		return result
	}
	writeSchema := func(set bool) map[string]any {
		properties := map[string]any{
			"key": key, "scope": scope,
			"expected_revision": map[string]any{"type": "integer", "minimum": 0, "maximum": int64(math.MaxInt64 - 1), "description": "Use 0 if this scope has no recorded revision."},
			"idempotency_key":   map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Reuse this exact key and request after an unknown outcome."},
			"target_project":    target,
		}
		required := []string{"key", "scope", "expected_revision", "idempotency_key"}
		if set {
			properties["value"] = map[string]any{"type": "string", "description": "Canonical value declared by the setting descriptor."}
			required = append(required, "value")
		}
		return schema(properties, required...)
	}
	return []definition{
		{"setting_list", "Discover typed operator settings, including their defaults, scopes, effects and authorities. For current project review defaults for new PRs, call review_policy_read with include_effective_round_defaults=true (read-only).", schema(map[string]any{})},
		{"setting_read", "Read a typed operator setting's effective value, allowed values and current revisions for both scopes. No provider work.", schema(map[string]any{"key": key, "target_project": target}, "key")},
		{"setting_set", "Set a live operator setting. Requires the write authority the descriptor names for the selected scope, its current revision and an explicit idempotency key. Settings with a store share that record's revision. Turning on settings.review.automatic_hosted or settings.review.automatic_cli authorizes automatic reviews with your credential in the acting worker's name.", writeSchema(true)},
		{"setting_reset", "Clear one setting override and inherit the remaining value. Requires the write authority the descriptor names for the selected scope, its current revision and an explicit idempotency key.", writeSchema(false)},
		{"setting_history", "Read a newest-first audit page for one setting and scope.", schema(map[string]any{
			"key": key, "scope": scope,
			"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
			"cursor": map[string]any{"type": "string", "minLength": 1, "maxLength": 4096},
		}, "key", "scope")},
	}
}

func settingTool(name string) bool { return strings.HasPrefix(name, "setting_") }

// forProject runs a settings call against another project the credential
// manages, without an acting worker, when target_project was given.
func forProject(c *client.Client, project string, call func(*client.Client) (any, error)) (any, error) {
	if project != "" {
		var err error
		if c, err = c.ForProject(project); err != nil {
			return nil, err
		}
	}
	return call(c)
}
