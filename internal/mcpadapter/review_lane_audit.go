package mcpadapter

import "encoding/json"

const reviewDecisionHistoryDescription = "Read bounded actual scheduler decisions for this project/channel, including candidate heads/outcomes/reasons and selected PR, with condensed repeat counts. Newest first (limit: default 50, maximum 100). Retention: 7 days and at most 256 entries per lane. Missing history is not proof no decisions occurred. Provider-free read; does not affect live diagnostics or admission."
const reviewDecisionHistoryBeforeDescription = "Exclusive sequence cursor for older retained entries; omit for the newest page."
const reviewDecisionHistoryLimitDescription = "Maximum entries to return (default 50, maximum 100)."

type reviewLaneAudit struct {
	Channel string `json:"channel"`
	Before  *int64 `json:"before"`
	Limit   *int   `json:"limit"`
}

func reviewLaneAuditArguments(name string, data json.RawMessage) (arguments, error) {
	var v reviewLaneAudit
	fields, err := decodeReviewIntegerArguments(data, &v, "before", "limit")
	if err != nil || (v.Channel != "cli" && v.Channel != "hosted") {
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
			p["before"] = map[string]any{"type": "integer", "minimum": 1, "description": reviewDecisionHistoryBeforeDescription}
			p["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": reviewDecisionHistoryLimitDescription}
		}
		return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"channel"}, "properties": p}
	}
	return []definition{
		{"review_lane_diagnostic", "Read retained source and local review lane facts. No provider or admission action.", schema(false)},
		{"review_selection_decision_history", reviewDecisionHistoryDescription, schema(true)},
	}
}
