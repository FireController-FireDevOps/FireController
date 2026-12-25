package mcpadapter

import (
	"bytes"
	"encoding/json"
	"math"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func projectRoleTool(name string) bool {
	switch name {
	case "worker_role_read", "worker_role_replace", "project_roles_list", "project_role_set", "project_role_history":
		return true
	}
	return false
}
func projectRoleArguments(name string, data json.RawMessage) (arguments, error) {
	var a arguments
	if len(data) == 0 {
		data = []byte("{}")
	}
	if len(data) > 64<<10 || strictjson.Validate(data) != nil {
		return a, invalidArguments()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return a, invalidArguments()
	}
	for _, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return a, invalidArguments()
		}
	}
	switch name {
	case "project_roles_list":
		if strictjson.Decode(data, &struct{}{}) != nil {
			return a, invalidArguments()
		}
	case "worker_role_read":
		var v struct {
			Worker string `json:"worker_id,omitempty"`
		}
		if strictjson.Decode(data, &v) != nil || v.Worker != "" && !validID(v.Worker) {
			return a, invalidArguments()
		}
		a.worker = v.Worker
	case "worker_role_replace":
		var v struct {
			Worker   string  `json:"worker_id,omitempty"`
			Key      string  `json:"idempotency_key"`
			Revision *int64  `json:"expected_revision"`
			Body     *string `json:"body"`
		}
		if strictjson.Decode(data, &v) != nil || v.Worker != "" && !validID(v.Worker) || v.Revision == nil || v.Body == nil || !validKey(v.Key) {
			return a, invalidArguments()
		}
		a.worker, a.key = v.Worker, v.Key
		a.roleBrief = client.ReplaceRoleBriefRequest{ExpectedRevision: *v.Revision, Body: *v.Body}
		if client.ValidateRoleBriefRequest(a.roleBrief) != nil {
			return a, invalidArguments()
		}
	case "project_role_set":
		var v struct {
			Role     string  `json:"role"`
			Worker   *string `json:"worker_id"`
			Key      string  `json:"idempotency_key"`
			Revision *int64  `json:"expected_revision"`
		}
		if strictjson.Decode(data, &v) != nil || !client.ValidRoleName(v.Role) || v.Worker == nil || *v.Worker != "" && !client.ValidRoleWorkerID(*v.Worker) || !validKey(v.Key) || v.Revision == nil || *v.Revision < 0 || *v.Revision == math.MaxInt64 {
			return a, invalidArguments()
		}
		a.id, a.key = v.Role, v.Key
		a.projectRole = client.SetProjectRoleRequest{ExpectedRevision: *v.Revision, WorkerID: *v.Worker}
	case "project_role_history":
		var v struct {
			Role   string  `json:"role"`
			Limit  *int    `json:"limit,omitempty"`
			Cursor *string `json:"cursor,omitempty"`
		}
		if strictjson.Decode(data, &v) != nil || !client.ValidRoleName(v.Role) {
			return a, invalidArguments()
		}
		a.id, a.limit = v.Role, 20
		if v.Limit != nil {
			if *v.Limit < 1 || *v.Limit > 100 {
				return a, invalidArguments()
			}
			a.limit = *v.Limit
		}
		if v.Cursor != nil {
			if !validEventCursor(*v.Cursor) {
				return a, invalidArguments()
			}
			a.cursor = *v.Cursor
		}
	default:
		return a, invalidArguments()
	}
	return a, nil
}
func projectRoleDefinitions() []definition {
	schema := func(p map[string]any, req ...string) map[string]any {
		v := map[string]any{"type": "object", "properties": p, "additionalProperties": false}
		if len(req) > 0 {
			v["required"] = req
		}
		return v
	}
	worker := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	body := map[string]any{"type": "string", "maxLength": 8192}
	key := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	role := map[string]any{"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$"}
	revision := map[string]any{"type": "integer", "minimum": 0, "maximum": int64(math.MaxInt64 - 1)}
	return []definition{
		{"worker_role_read", "Read one same-project worker's retained role brief; defaults to the bound worker. Context only, never authorization.", schema(map[string]any{"worker_id": worker})},
		{"worker_role_replace", "Replace one same-project worker's role brief under its independent revision. UTF-8 body at most 8192 bytes. Retain the same key and request after uncertain results.", schema(map[string]any{"worker_id": worker, "idempotency_key": key, "expected_revision": revision, "body": body}, "idempotency_key", "expected_revision", "body")},
		{"project_roles_list", "List up to 64 current responsibilities in this project; 'contact' remains the built-in project contact.", schema(map[string]any{})},
		{"project_role_set", "Set a role's exact active worker or vacate it with an empty worker_id. Supply the current revision and exact key. This does not change credential permissions.", schema(map[string]any{"role": role, "worker_id": map[string]any{"type": "string", "maxLength": 256}, "idempotency_key": key, "expected_revision": revision}, "role", "worker_id", "idempotency_key", "expected_revision")},
		{"project_role_history", "Read one role's immutable history page in the selected project, with an opaque scope-bound cursor.", schema(map[string]any{"role": role, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100}, "cursor": map[string]any{"type": "string", "minLength": 1, "maxLength": 4096}}, "role")},
	}
}
