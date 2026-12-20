package mcpadapter

import (
	"encoding/json"
	"github.com/benhook1013/FireController/internal/strictjson"
)

type reviewLaneAudit struct {
	Channel string `json:"channel"`
	Before  *int64 `json:"before"`
	Limit   *int   `json:"limit"`
}

func reviewLaneAuditArguments(name string, data json.RawMessage) (arguments, error) {
	var v reviewLaneAudit
	var fields map[string]json.RawMessage
	if len(data) > 4096 || strictjson.Decode(data, &v) != nil || json.Unmarshal(data, &fields) != nil || fields == nil || (v.Channel != "cli" && v.Channel != "hosted") {
		return arguments{}, invalidArguments()
	}
	a := arguments{auditChannel: v.Channel, auditLimit: 50}
	for key := range fields {
		switch key {
		case "channel":
		case "before":
			if name != "review_selection_decision_history" || v.Before == nil || *v.Before < 1 {
				return arguments{}, invalidArguments()
			}
			a.auditBefore = *v.Before
		case "limit":
			if name != "review_selection_decision_history" || v.Limit == nil || *v.Limit < 1 || *v.Limit > 100 {
				return arguments{}, invalidArguments()
			}
			a.auditLimit = *v.Limit
		default:
			return arguments{}, invalidArguments()
		}
	}
	return a, nil
}
func reviewLaneAuditDefinitions() []definition {
	schema := func(decisions bool) map[string]any {
		p := map[string]any{"channel": map[string]any{"type": "string", "enum": []string{"cli", "hosted"}}}
		if decisions {
			p["before"] = map[string]any{"type": "integer", "minimum": 1}
			p["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 100}
		}
		return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"channel"}, "properties": p}
	}
	return []definition{
		{"review_lane_diagnostic", "Read retained source and local review lane facts. No provider or admission action.", schema(false)},
		{"review_selection_decision_history", "Page retained local selection decisions. No provider or admission action.", schema(true)},
	}
}
