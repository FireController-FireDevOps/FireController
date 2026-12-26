package mcpadapter

import (
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func reviewDeferredArguments(raw json.RawMessage) (arguments, error) {
	var args arguments
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var supplied map[string]json.RawMessage
	if len(raw) > 8192 || strictjson.Validate(raw) != nil || json.Unmarshal(raw, &supplied) != nil || supplied == nil {
		return args, invalidArguments()
	}
	for _, key := range []string{"pull_number", "limit"} {
		if field, ok := supplied[key]; ok {
			normalized, err := normalizeIntegerArgument(field)
			if err != nil {
				return args, err
			}
			supplied[key] = normalized
		}
	}
	normalized, err := json.Marshal(supplied)
	if err != nil || strictjson.Decode(normalized, &args.reviewDeferred) != nil ||
		client.ValidateReviewDeferredOptions(args.reviewDeferred) != nil {
		return args, invalidArguments()
	}
	// The client uses zero values to mean omitted. At the wire boundary an
	// explicitly supplied zero, empty string, or null is invalid instead.
	if (supplied["pull_number"] != nil && args.reviewDeferred.PullNumber == 0) ||
		(supplied["limit"] != nil && args.reviewDeferred.Limit == 0) ||
		(supplied["cursor"] != nil && args.reviewDeferred.Cursor == "") {
		return args, invalidArguments()
	}
	return args, nil
}

func reviewDeferredDefinition() definition {
	return definition{"review_deferred_list", "List this project's deferred findings across native, Hosted, Subagent and routed decisions, newest first. Omit pull_number to include project route entries with no PR (source route_entry, pull_number 0). Supply it to select one source or receiving PR. Provider-free read. To collect one, re-decide it as accepted (review_finding_decide / review_route_decide) and record its fix to remove it from the list.", map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"pull_number": map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647},
		"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 50},
		"cursor":      map[string]any{"type": "string", "minLength": 1, "maxLength": 4096},
	}}}
}
