package mcpadapter

import (
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func wakeLocationTool(name string) bool {
	return name == "worker_wake_location_read" || name == "worker_wake_location_claim" || name == "worker_role_read" || name == "worker_role_replace" || name == "people_list" || name == "project_roles_list" || name == "project_role_set" || name == "project_role_history"
}

func wakeLocationArguments(name string, data json.RawMessage) (arguments, error) {
	var args arguments
	if name == "project_role_set" {
		// worker_id here is the new holder, and empty vacates the role.
		var in struct {
			Key      string  `json:"idempotency_key"`
			Role     string  `json:"role"`
			Worker   *string `json:"worker_id"`
			Revision *int64  `json:"expected_revision"`
		}
		if len(data) > 16<<10 || strictjson.Decode(data, &in) != nil || !validKey(in.Key) || !client.ValidRoleName(in.Role) || in.Worker == nil || *in.Worker != "" && !validID(*in.Worker) || in.Revision == nil || *in.Revision < 0 {
			return args, invalidArguments()
		}
		args.role, args.key = in.Role, in.Key
		args.roleSet = client.SetProjectRoleRequest{ExpectedRevision: *in.Revision, WorkerID: *in.Worker}
		return args, nil
	}
	cleaned, worker, ok := selectedWorkerArguments(data)
	if !ok {
		return args, invalidArguments()
	}
	args.worker = worker
	if len(cleaned) == 0 {
		cleaned = []byte("{}")
	}
	if len(cleaned) > 128<<10 || strictjson.Validate(cleaned) != nil {
		return args, invalidArguments()
	}
	if name == "worker_role_replace" {
		var in struct {
			Key      string  `json:"idempotency_key"`
			Revision *int64  `json:"expected_revision"`
			Body     *string `json:"body"`
		}
		if len(cleaned) > 128<<10 || strictjson.Decode(cleaned, &in) != nil || !validKey(in.Key) || in.Revision == nil || in.Body == nil {
			return args, invalidArguments()
		}
		args.roleBrief = client.ReplaceRoleBriefRequest{ExpectedRevision: *in.Revision, Body: *in.Body}
		if client.ValidateRoleBriefRequest(args.roleBrief) != nil {
			return args, invalidArguments()
		}
		args.key = in.Key
		return args, nil
	}
	if name == "project_role_history" {
		var in struct {
			Role   string `json:"role"`
			Limit  int    `json:"limit,omitempty"`
			Cursor string `json:"cursor,omitempty"`
		}
		if worker != "" || strictjson.Decode(cleaned, &in) != nil || !client.ValidRoleName(in.Role) || in.Limit < 0 || in.Limit > 100 || len(in.Cursor) > 32 {
			return args, invalidArguments()
		}
		args.role = in.Role
		args.limit, args.cursor = in.Limit, in.Cursor
		return args, nil
	}
	if name == "project_roles_list" || name == "people_list" {
		if worker != "" || strictjson.Decode(cleaned, &struct{}{}) != nil {
			return args, invalidArguments()
		}
		return args, nil
	}
	if name == "worker_wake_location_read" || name == "worker_role_read" {
		if strictjson.Decode(cleaned, &struct{}{}) != nil {
			return args, invalidArguments()
		}
		return args, nil
	}
	var in struct {
		Key      string `json:"idempotency_key"`
		Kind     string `json:"kind"`
		Host     string `json:"host,omitempty"`
		Target   string `json:"target"`
		HostWake bool   `json:"host_wake,omitempty"`
	}
	if strictjson.Decode(cleaned, &in) != nil || !validKey(in.Key) {
		return args, invalidArguments()
	}
	if problem := workerspawn.WakeTargetProblem(in.Kind, in.Target); problem != "" {
		return args, &Diagnostic{
			Code: "invalid_arguments", Message: problem, Action: "Claim again with that value. No request was sent.",
			Details: map[string]any{"field": "target", "reason": "not_a_chat_id"},
		}
	}
	args.wakeLocation = client.WakeLocationClaim{Kind: in.Kind, Host: in.Host, Target: in.Target, HostWake: in.HostWake}
	if client.ValidateWakeLocationClaim(args.wakeLocation) != nil {
		return args, invalidArguments()
	}
	args.key = in.Key
	return args, nil
}

func wakeLocationDefinitions() []definition {
	token := func(max int) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "maxLength": max, "pattern": "^[A-Za-z0-9._:-]+$"}
	}
	worker := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	return []definition{
		{"worker_role_read", "Read the selected same-project worker's (default acting worker) role brief: one free-text 'who I am and how I work' that the worker keeps tidy. Revision 0 means none yet. doctor also returns it.", map[string]any{"type": "object", "properties": map[string]any{"worker_id": worker}, "additionalProperties": false}},
		{"worker_role_replace", "Replace the selected same-project worker's (default acting worker) whole role brief with an explicit expected_revision and idempotency key. One free-text field of at most 8 KiB (light headings like 'Who I am' / 'How I work' are fine). Record standing instructions the user gives this worker here, merged tidily rather than appended forever.", map[string]any{"type": "object", "properties": map[string]any{
			"worker_id":         worker,
			"idempotency_key":   map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
			"expected_revision": map[string]any{"type": "integer", "minimum": 0},
			"body":              map[string]any{"type": "string", "maxLength": 8192},
		}, "required": []string{"idempotency_key", "expected_revision", "body"}, "additionalProperties": false}},
		{"project_roles_list", "List this project's roles: named responsibilities (for example coordinator, review-queue-owner) each pointing at one worker, with state held, vacant or vacant_holder_retired. Message a role with recipient_worker_id role:NAME (or coordinator for that role).", map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}},
		{"people_list", "List the people on this project: those who sign in to the website and can change it. Use a name from here in for_user when only that person can answer a question, and in asked_by for whoever asked for a job.", map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}},
		{"project_role_set", "Move a role to an active worker of this project (or vacate it with worker_id \"\"), with an explicit expected_revision (0 for a new role) and idempotency key. One change moves every message and notice addressed to the role; history keeps each move. coordinator is the worker that runs the project for its user; it receives notices nobody owns; review-queue-owner receives every review notice.", map[string]any{"type": "object", "properties": map[string]any{
			"role":              map[string]any{"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$"},
			"worker_id":         map[string]any{"type": "string", "maxLength": 128},
			"idempotency_key":   map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
			"expected_revision": map[string]any{"type": "integer", "minimum": 0},
		}, "required": []string{"role", "worker_id", "idempotency_key", "expected_revision"}, "additionalProperties": false}},
		{"project_role_history", "Read one role's moves, newest first, one page at a time.", map[string]any{"type": "object", "properties": map[string]any{
			"role":   map[string]any{"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$"},
			"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
			"cursor": map[string]any{"type": "string", "minLength": 1, "maxLength": 32},
		}, "required": []string{"role"}, "additionalProperties": false}},
		{"worker_wake_location_read", "Read where the selected same-project worker (default bound worker) last said its agent lives, so a local wake helper can wake that chat, and whether an agent is connected now (contact). Revision 0 means no claim.", map[string]any{"type": "object", "properties": map[string]any{"worker_id": worker}, "additionalProperties": false}},
		{"worker_wake_location_claim", "Say where this worker's agent lives now so FireController messages and job assignments can wake this chat. Call it once at chat start. Codex: kind codex, target the ID your launch message gives or that `echo \"$CODEX_THREAD_ID\"` prints in your shell, host from `hostname`. Claude Code: kind claude, target the ID that `echo \"$CLAUDE_CODE_SESSION_ID\"` prints in your shell, host from `hostname`. Send the printed value, never the variable name. claude.ai session: kind routine, target the trig_ id of the routine pinned to this session, no host. A worker's own Codex claim or a host-spawned Claude Code claim is served to the machine's host wake helper. The legacy host_wake option is ignored. The newest claim wins and replaces any other chat; repeating the current claim is unchanged.", map[string]any{"type": "object", "properties": map[string]any{
			"worker_id":       worker,
			"idempotency_key": map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
			"kind":            map[string]any{"type": "string", "enum": []string{"codex", "claude", "routine"}},
			"host":            token(253),
			// No pattern: a connector would refuse a placeholder with a bare
			// pattern error and hide the message that says how to find the ID.
			"target":    map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "description": "The chat's real ID (a UUID) for codex and claude, or the trig_ ID for routine. Variables are not expanded here."},
			"host_wake": map[string]any{"type": "boolean"},
		}, "required": []string{"idempotency_key", "kind", "target"}, "additionalProperties": false}},
	}
}
