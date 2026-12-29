package mcpadapter

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func messageWaitArguments(data json.RawMessage) (arguments, error) {
	var args arguments
	if len(data) > 8<<10 || strictjson.Validate(data) != nil {
		return args, invalidArguments()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return args, invalidArguments()
	}
	for _, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return args, invalidArguments()
		}
	}
	var in struct {
		Cursor             string `json:"cursor"`
		Limit              *int   `json:"limit,omitempty"`
		WaitSeconds        *int   `json:"wait_seconds,omitempty"`
		IncludeAssignments bool   `json:"include_assignments,omitempty"`
	}
	if strictjson.Decode(data, &in) != nil {
		return args, invalidArguments()
	}
	args.assignments = in.IncludeAssignments
	args.cursor, args.limit, args.messageWaitSeconds = in.Cursor, client.MessageWaitDefaultLimit, toolWaitDefault(client.MessageWaitDefaultSeconds)
	if in.Limit != nil {
		args.limit = *in.Limit
	}
	if in.WaitSeconds != nil {
		args.messageWaitSeconds = *in.WaitSeconds
	}
	if args.messageWaitSeconds < 1 || args.messageWaitSeconds > client.MessageWaitMaxSeconds {
		return args, fieldDiagnostic("wait_seconds", fmt.Sprintf("an integer from 1 through %d", client.MessageWaitMaxSeconds))
	}
	if client.ValidateMessageWait(args.cursor, args.limit, args.messageWaitSeconds) != nil {
		return args, invalidArguments()
	}
	return args, nil
}

func messageWaitDefinition() definition {
	return definition{"wait_for_messages", fmt.Sprintf("Wait for new incoming-message events after the bound-worker cursor; one compact page or timeout (default %ds, max %ds). Set include_assignments to also complete on assignment and unassignment notices. Bodies require conversation reads; assignment details require job reads. No acknowledgments or provider work. Temporary disconnects may reconnect from the last validated cursor within the original call budget. Subsequent waits are explicit calls. Background delivery depends on host.", toolWaitDefault(client.MessageWaitDefaultSeconds), client.MessageWaitMaxSeconds), map[string]any{"type": "object", "properties": map[string]any{"cursor": map[string]any{"type": "string", "minLength": 1, "maxLength": 4096}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": client.MessageWaitMaxLimit}, "include_assignments": map[string]any{"type": "boolean"}, "wait_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": client.MessageWaitMaxSeconds, "default": toolWaitDefault(client.MessageWaitDefaultSeconds)}}, "required": []string{"cursor"}, "additionalProperties": false}}
}
