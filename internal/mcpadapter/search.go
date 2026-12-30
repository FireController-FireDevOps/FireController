package mcpadapter

import (
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const maxSearchArguments = 32 << 10

func searchArguments(raw json.RawMessage) (arguments, error) {
	var args arguments
	var supplied map[string]json.RawMessage
	// JSON can escape each ASCII byte as six bytes; allow the 4096-byte cursor
	// and 200-byte query in that form while retaining a finite wire bound.
	if len(raw) > maxSearchArguments || strictjson.Validate(raw) != nil || json.Unmarshal(raw, &supplied) != nil {
		return args, invalidArguments()
	}
	if field, ok := supplied["limit"]; ok {
		normalized, err := normalizeIntegerArgument(field)
		if err != nil {
			return args, err
		}
		supplied["limit"] = normalized
	}
	normalized, err := json.Marshal(supplied)
	if err != nil || strictjson.Decode(normalized, &args.search) != nil || client.ValidateSearchOptions(args.search) != nil ||
		supplied["limit"] != nil && args.search.Limit == 0 || supplied["kind"] != nil && args.search.Kind == "" || supplied["cursor"] != nil && !validEventCursor(args.search.Cursor) {
		return args, invalidArguments()
	}
	return args, nil
}

func searchDefinition() definition {
	return definition{"project_search", "Search this project's history by words: job titles, briefs and every retained progress entry, notes, and review findings with their decisions and fixes, whatever their age or status. Use it before starting work or deciding a finding, to see if it came up before. The query is limited to 12 terms (unquoted words or quoted phrases) and 200 UTF-8 bytes. Every unquoted word must match independently; punctuation and emoji separate words. A word longer than one Unicode code point after folding also matches longer words starting with it; one-code-point words match exactly. A \"quoted phrase\" matches consecutive exact words in order. IDs, commit SHAs and PR numbers work as words. Without kind it returns the best few of each kind plus counts; with kind it pages with cursor. Read a full match with job_read, job_progress_history, note_read or review_run (a finding's id is its run ID; finding is its position, and source_finding_id stays the same if an import reorders them). Plain text search: no model, no provider, no writes. Inbox messages are not searched.", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"query"}, "properties": map[string]any{
		"query":  map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "description": "At most 200 UTF-8 bytes (fewer characters when they use multiple bytes)."},
		"kind":   map[string]any{"type": "string", "enum": []string{"job", "note", "finding"}},
		"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "Default 20, or 5 of each kind without kind."},
		"cursor": map[string]any{"type": "string", "minLength": 1, "maxLength": 4096, "description": "From the previous page of the same query and kind."},
	}}}
}
