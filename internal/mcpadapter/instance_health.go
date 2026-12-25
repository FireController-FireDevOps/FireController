package mcpadapter

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

type healthToolCall struct {
	name, id, note, key string
	kind, state, detail string
	reference           string
	all                 bool
	limit               int
	settings            client.ReplaceHealthSettingsRequest
}

func healthTool(name string) bool {
	switch name {
	case "health_issues_list", "health_issue_read", "health_issue_resolve", "health_settings_read", "health_settings_replace", "health_test_push", "health_issue_report":
		return true
	}
	return false
}

func healthWrite(name string) bool {
	return name == "health_issue_resolve" || name == "health_settings_replace" || name == "health_test_push" || name == "health_issue_report"
}

func healthArguments(name string, data json.RawMessage) (arguments, error) {
	if len(data) == 0 {
		data = []byte("{}")
	}
	var in struct {
		All       *bool    `json:"all"`
		Limit     *int     `json:"limit"`
		IssueID   *string  `json:"issue_id"`
		Note      *string  `json:"note"`
		Key       *string  `json:"idempotency_key"`
		Home      *string  `json:"home_project"`
		Operators []string `json:"operators"`
		Kind      *string  `json:"kind"`
		State     *string  `json:"state"`
		Detail    *string  `json:"detail"`
		Reference *string  `json:"reference"`
	}
	var fields map[string]json.RawMessage
	if len(data) > 16<<10 || json.Unmarshal(data, &fields) != nil || fields == nil {
		return arguments{}, invalidArguments()
	}
	for _, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return arguments{}, invalidArguments()
		}
	}
	if strictjson.Decode(data, &in) != nil {
		return arguments{}, invalidArguments()
	}
	call := &healthToolCall{name: name}
	valid := true
	switch name {
	case "health_issues_list":
		valid = in.IssueID == nil && in.Note == nil && in.Key == nil && in.Home == nil && in.Operators == nil && (in.Limit == nil || *in.Limit >= 1 && *in.Limit <= 100)
		if in.All != nil {
			call.all = *in.All
		}
		if in.Limit != nil {
			call.limit = *in.Limit
		}
	case "health_issue_read":
		valid = in.IssueID != nil && in.All == nil && in.Limit == nil && in.Note == nil && in.Key == nil && in.Home == nil && in.Operators == nil
	case "health_issue_resolve":
		valid = in.IssueID != nil && in.Note != nil && in.Key != nil && in.All == nil && in.Limit == nil && in.Home == nil && in.Operators == nil
	case "health_settings_read":
		valid = in.IssueID == nil && in.All == nil && in.Limit == nil && in.Note == nil && in.Key == nil && in.Home == nil && in.Operators == nil
	case "health_settings_replace":
		valid = in.Home != nil && in.Key != nil && in.IssueID == nil && in.All == nil && in.Limit == nil && in.Note == nil
	case "health_test_push":
		valid = in.Key != nil && in.IssueID == nil && in.All == nil && in.Limit == nil && in.Note == nil && in.Home == nil && in.Operators == nil
	}
	reportOnly := in.Kind != nil || in.State != nil || in.Detail != nil || in.Reference != nil
	if name == "health_issue_report" {
		valid = in.Kind != nil && in.State != nil && in.Key != nil && in.IssueID == nil && in.All == nil && in.Limit == nil && in.Note == nil && in.Home == nil && in.Operators == nil
	} else if reportOnly {
		valid = false
	}
	if !valid || in.Key != nil && !validKey(*in.Key) {
		return arguments{}, invalidArguments()
	}
	deref := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	call.id, call.note, call.key, call.settings.OperationsHomeProjectID = deref(in.IssueID), deref(in.Note), deref(in.Key), deref(in.Home)
	call.settings.Operators = in.Operators
	call.kind, call.state, call.detail, call.reference = deref(in.Kind), deref(in.State), deref(in.Detail), deref(in.Reference)
	switch name {
	case "health_issue_read":
		valid = client.ValidHealthIssueID(call.id)
	case "health_issue_resolve":
		valid = client.ValidHealthResolution(call.id, call.note)
	case "health_settings_replace":
		valid = call.settings.Valid()
	case "health_issue_report":
		valid = client.ValidHealthReport(call.kind, call.state, call.detail, call.reference)
	}
	if !valid {
		return arguments{}, invalidArguments()
	}
	return arguments{health: call}, nil
}

func executeHealthTool(ctx context.Context, service *client.Client, call *healthToolCall) (any, error) {
	switch call.name {
	case "health_issues_list":
		return service.HealthIssues(ctx, call.all, call.limit)
	case "health_issue_read":
		return service.HealthIssue(ctx, call.id)
	case "health_issue_resolve":
		return service.ResolveHealthIssue(ctx, call.key, call.id, call.note)
	case "health_settings_read":
		return service.HealthSettings(ctx)
	case "health_settings_replace":
		return service.ReplaceHealthSettings(ctx, call.key, call.settings)
	case "health_issue_report":
		return service.ReportHealthIssue(ctx, call.key, "", call.kind, call.state, call.detail, call.reference)
	default:
		return service.HealthTestPush(ctx, call.key)
	}
}

func healthDefinitions() []definition {
	issue := map[string]any{"type": "string", "pattern": "^health_issue_[0-9a-f]{32}$"}
	key := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	// JSON Schema bounds characters; runtime also enforces the 128 UTF-8 byte
	// limit and checks that the administrator can select the existing project.
	project := map[string]any{
		"type": "string", "minLength": 1, "maxLength": 128,
		"pattern":     "^[^/\\\\%?#\\x00-\\x20\\x7f-\\x9f\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+$",
		"not":         map[string]any{"enum": []string{".", ".."}},
		"description": "Canonical or retained project identifier, at most 128 UTF-8 bytes.",
	}
	object := func(properties map[string]any, required ...string) map[string]any {
		schema := map[string]any{"type": "object", "additionalProperties": false, "properties": properties}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	report := object(map[string]any{"kind": map[string]any{"type": "string", "enum": []string{"controller_fault", "wake_failed", "wake_stuck"}}, "state": map[string]any{"type": "string", "enum": []string{"open", "resolved"}}, "detail": map[string]any{"type": "string", "maxLength": 300}, "reference": map[string]any{"type": "string", "pattern": "^[a-z]+(_[a-z]+)*_[0-9a-f]{32}$"}, "idempotency_key": key}, "kind", "state", "idempotency_key")
	report["if"] = map[string]any{"required": []string{"reference"}}
	report["then"] = map[string]any{"properties": map[string]any{
		"kind": map[string]any{"const": "controller_fault"},
	}}
	return []definition{
		{"health_issues_list", "List instance health issues (backups, unclean restarts, stuck review operations, disk, memory, wake problems, reported controller faults): open ones by default, or recent ones of every state with all. Visible to instance administrators and, in the operations home project, to its operator workers and managers. Read-only.", object(map[string]any{"all": map[string]any{"type": "boolean"}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100}})},
		{"health_issue_read", "Read one instance health issue with its detail, notice and push times. Read-only.", object(map[string]any{"issue_id": issue}, "issue_id")},
		{"health_issue_resolve", "Close one open instance health issue by hand with a short note, for kinds that do not clear themselves.", object(map[string]any{"issue_id": issue, "note": map[string]any{"type": "string", "minLength": 1, "maxLength": 300}, "idempotency_key": key}, "issue_id", "note", "idempotency_key")},
		{"health_settings_read", "Read the operations home project, its operator workers and whether a phone push topic is configured. Read-only.", object(map[string]any{})},
		{"health_settings_replace", "Replace the operations home project and its operator workers (at most 16, all in that project). Instance administrators only.", object(map[string]any{"home_project": project, "operators": map[string]any{"type": "array", "maxItems": 16, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 4096}}, "idempotency_key": key}, "home_project", "idempotency_key")},
		{"health_issue_report", "Tell whoever runs this FireController about a problem, from any project. Use kind controller_fault when FireController itself misbehaves: a wrong or missing import, a recovery or command refused when the facts say it should work, an internal error, or access the agent lacks (a connector grant or credential). Only controller_fault accepts an optional reference: the operation, attempt or other FireController ID. Put the error code and key facts in detail. Do not message a worker for this. For wake_failed and wake_stuck, omit reference; both are for the wake helper. A repeated open of the same kind and reference only bumps the one open issue; resolved closes it. Warning, critical after 24 hours open.", report},
		{"health_test_push", "Send one 'FireController test alert' phone push to the configured topic, at most one attempt per minute per daemon process. Restarting the daemon resets the cooldown.", object(map[string]any{"idempotency_key": key}, "idempotency_key")},
	}
}
