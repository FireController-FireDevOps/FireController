package mcpadapter

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func subagentTool(name string) bool {
	return name == "review_subagent_record" || name == "review_subagent_read" || name == "review_subagent_update"
}
func subagentWrite(name string) bool {
	return name == "review_subagent_record" || name == "review_subagent_update"
}

func subagentArguments(name string, data json.RawMessage) (arguments, error) {
	var args arguments
	// Binding selectors and the key are outside the bounded public document.
	if !subagentTool(name) || len(data) > (256<<10)+1024 || strictjson.Validate(data) != nil {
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
	if name != "review_subagent_record" {
		if strictjson.Decode(fields["run_id"], &args.id) != nil || client.ValidateSubagentRunID(args.id) != nil {
			return args, invalidArguments()
		}
		delete(fields, "run_id")
	}
	if name == "review_subagent_read" {
		if len(fields) != 0 {
			return arguments{}, invalidArguments()
		}
		return args, nil
	}
	if strictjson.Decode(fields["idempotency_key"], &args.key) != nil || !validKey(args.key) {
		return arguments{}, invalidArguments()
	}
	delete(fields, "idempotency_key")
	document, err := json.Marshal(fields)
	if err != nil {
		return arguments{}, invalidArguments()
	}
	if name == "review_subagent_record" {
		args.subagentRecord, err = client.DecodeSubagentRecordDocument(document)
	} else {
		args.subagentUpdate, err = client.DecodeSubagentUpdateDocument(document)
	}
	if err != nil {
		var field *client.Error
		if name == "review_subagent_record" && errors.As(err, &field) && field.Code == "validation_failed" {
			// The canonical document validator owns these field names and
			// requirements; it never includes private request values.
			return arguments{}, diagnostic("invalid_arguments", field.Message, field.Action+" No request was sent.")
		}
		return arguments{}, invalidArguments()
	}
	return args, nil
}
