package mcpadapter

import "encoding/json"

func jobChangesArguments(data json.RawMessage) (arguments, error) {
	var args arguments
	var input struct {
		Days json.RawMessage `json:"days"`
	}
	if !ownerDecode(data, &input) {
		return args, invalidArguments()
	}
	if input.Days != nil {
		normalized, err := normalizeIntegerArgument(input.Days)
		if err != nil || json.Unmarshal(normalized, &args.changesDays) != nil || args.changesDays < 1 || args.changesDays > 30 {
			return args, invalidArguments()
		}
	}
	return args, nil
}

func jobChangesDefinition() definition {
	return definition{"job_changes_list", "Read the What changed page: entries from explicitly authored job summaries, newest first. at_is_latest_possible_start=true means written by at, not necessarily on that date. Optional days, 1-30 (default 14). Read-only.", map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"days": map[string]any{"type": "integer", "minimum": 1, "maximum": 30},
	}}}
}
