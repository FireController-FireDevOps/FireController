package mcpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"math"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

type ownerManagementInvocation struct {
	name, key, id, repository string
	project, cursor, confirm  string
	archived                  bool
	create                    client.CreateProjectRequest
	add                       client.AddProjectCredentialRequest
	includeEffectiveDefaults  bool
	policy                    client.ConfigureReviewPolicyRequest
	execution                 client.ConfigureReviewExecutionRequest
	worker                    client.CreateWorkerRequest
	grant                     client.GrantProjectCredentialRequest
	update                    client.UpdateProjectCredentialRequest
}

func ownerManagementTool(name string) bool {
	switch name {
	case "project_create", "project_list", "project_credentials_list", "project_archive", "project_restore", "project_delete", "project_credential_add", "project_credential_label", "review_policy_read", "review_policy_configure", "review_execution_configure", "worker_create", "worker_retirement_read", "worker_retire", "project_credential_grant", "project_credential_revoke", "project_credential_update", "project_repository_set":
		return true
	}
	return false
}
func ownerManagementWrite(name string) bool {
	return ownerManagementTool(name) && name != "review_policy_read" && name != "worker_retirement_read" && name != "project_list" && name != "project_credentials_list"
}
func ownerManagementDestructive(name string) bool {
	return ownerManagementWrite(name) && name != "project_create" && name != "worker_create" && name != "project_credential_grant" && name != "project_credential_add" && name != "project_credential_label" && name != "project_restore"
}
func ownerDecode(raw json.RawMessage, out any, required ...string) bool {
	return ownerDecodeBounded(32<<10, raw, out, required...)
}

func ownerDecodeBounded(bound int, raw json.RawMessage, out any, required ...string) bool {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if len(raw) > bound || strictjson.Decode(raw, out) != nil {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	for _, v := range fields {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return false
		}
	}
	for _, k := range required {
		if _, ok := fields[k]; !ok {
			return false
		}
	}
	return true
}
func ownerManagementArguments(name string, raw json.RawMessage) (arguments, error) {
	var args arguments
	in := &ownerManagementInvocation{name: name}
	if name == "project_list" {
		var input struct {
			IncludeArchived bool   `json:"include_archived"`
			Cursor          string `json:"cursor"`
		}
		if !ownerDecode(raw, &input) || len(input.Cursor) > 4096 {
			return args, invalidArguments()
		}
		in.archived, in.cursor = input.IncludeArchived, input.Cursor
		args.ownerManagement = in
		return args, nil
	}
	if name == "project_credentials_list" {
		var input struct {
			TargetProject string `json:"target_project"`
			CredentialID  string `json:"credential_id"`
			Cursor        string `json:"cursor"`
		}
		if !ownerDecode(raw, &input) || input.TargetProject != "" && !validID(input.TargetProject) ||
			len(input.Cursor) > 4096 || input.CredentialID != "" && (!validID(input.CredentialID) || input.Cursor == "") {
			return args, invalidArguments()
		}
		in.project, in.id, in.cursor = input.TargetProject, input.CredentialID, input.Cursor
		args.ownerManagement = in
		return args, nil
	}
	if name == "worker_retirement_read" {
		var input struct {
			Worker string `json:"worker_id"`
		}
		if !ownerDecode(raw, &input, "worker_id") || !validID(input.Worker) {
			return args, invalidArguments()
		}
		in.id = input.Worker
		args.ownerManagement = in
		return args, nil
	}
	if name == "review_policy_read" {
		var input struct {
			Include bool `json:"include_effective_round_defaults"`
		}
		if !ownerDecode(raw, &input) {
			return args, invalidArguments()
		}
		in.includeEffectiveDefaults = input.Include
		args.ownerManagement = in
		return args, nil
	}
	bound := 32 << 10
	if name == "review_execution_configure" {
		bound = (256 << 10) + 1024
	}
	if len(raw) > bound || strictjson.Validate(raw) != nil {
		return args, invalidArguments()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return args, invalidArguments()
	}
	if json.Unmarshal(fields["idempotency_key"], &in.key) != nil || !validKey(in.key) {
		return args, invalidArguments()
	}
	delete(fields, "idempotency_key")
	switch name {
	case "project_archive", "project_restore", "project_delete", "project_credential_add", "project_credential_label":
		if raw, ok := fields["target_project"]; ok {
			if json.Unmarshal(raw, &in.project) != nil || !validID(in.project) {
				return args, invalidArguments()
			}
			delete(fields, "target_project")
		}
	}
	idField := ""
	switch name {
	case "worker_retire":
		idField = "worker_id"
	case "project_credential_revoke", "project_credential_update", "project_credential_add", "project_credential_label":
		idField = "credential_id"
	}
	if idField != "" {
		if json.Unmarshal(fields[idField], &in.id) != nil || !validID(in.id) {
			return args, invalidArguments()
		}
		delete(fields, idField)
	}
	body, _ := json.Marshal(fields)
	valid := false
	switch name {
	case "review_policy_configure":
		valid = ownerDecode(body, &in.policy, "expected_revision", "required_channels", "max_review_files", "paused_channels") && client.ValidateConfigureReviewPolicy(in.policy) == nil
	case "review_execution_configure":
		valid = ownerDecodeBounded(256<<10, body, &in.execution, "expected_revision", "capability_id", "mode", "queue", "channels", "paused") && client.ValidateConfigureReviewExecution(in.execution) == nil
	case "project_create":
		valid = ownerDecode(body, &in.create, "name", "repository") && client.ValidateCreateProject(in.create) == nil
	case "worker_create":
		valid = ownerDecode(body, &in.worker, "name") && client.ValidateCreateWorker(in.worker) == nil
	case "project_credential_grant":
		valid = ownerDecode(body, &in.grant, "token_sha256", "permissions") && (fields["connector_worker_id"] == nil || validID(in.grant.ConnectorWorkerID)) && client.ValidateGrantProjectCredential(in.grant) == nil
	case "project_credential_label":
		var input struct {
			Label string `json:"label"`
		}
		valid = ownerDecode(body, &input, "label") && client.ValidateCredentialLabel(in.id, input.Label) == nil
		in.confirm = input.Label
	case "project_delete":
		var input struct {
			ConfirmHandle string `json:"confirm_handle"`
		}
		valid = ownerDecode(body, &input, "confirm_handle") && input.ConfirmHandle != ""
		in.confirm = input.ConfirmHandle

	case "project_credential_add":
		valid = ownerDecode(body, &in.add, "permissions") && client.ValidateAddProjectCredential(in.id, in.add) == nil
	case "worker_retire", "project_credential_revoke", "project_archive", "project_restore":
		valid = ownerDecode(body, &struct{}{})
	case "project_repository_set":
		var request struct {
			Repository string `json:"repository"`
		}
		valid = ownerDecode(body, &request, "repository") && client.ValidateRepositoryName(request.Repository) == nil
		in.repository = request.Repository
	case "project_credential_update":
		valid = ownerDecode(body, &in.update, "expected_permissions", "permissions") && client.ValidateUpdateProjectCredential(in.id, in.update) == nil
	}
	if !valid {
		return args, invalidArguments()
	}
	args.ownerManagement = in
	return args, nil
}
func executeOwnerManagement(ctx context.Context, c *client.Client, in *ownerManagementInvocation) (any, error) {
	if in.project != "" {
		var err error
		if c, err = c.ForProject(in.project); err != nil {
			return nil, err
		}
	}
	switch in.name {
	case "project_list":
		return c.ListProjects(ctx, in.archived, client.PageOptions{Limit: 100, Cursor: in.cursor})
	case "project_create":
		return c.CreateProject(ctx, in.key, in.create)
	case "project_delete":
		return c.DeleteProject(ctx, in.key, in.confirm)
	case "project_archive":
		return c.ArchiveProject(ctx, in.key)
	case "project_restore":
		return c.RestoreProject(ctx, in.key)
	case "project_credentials_list":
		return c.ProjectCredentialPage(ctx, in.id, in.cursor)
	case "project_credential_add":
		return c.AddProjectCredential(ctx, in.key, in.id, in.add)
	case "project_credential_label":
		return c.LabelProjectCredential(ctx, in.key, in.id, in.confirm)

	case "review_policy_read":
		if in.includeEffectiveDefaults {
			return c.ReadEffectiveReviewPolicy(ctx)
		}
		return c.ReviewPolicy(ctx)
	case "review_policy_configure":
		return c.ConfigureReviewPolicy(ctx, in.key, in.policy)
	case "review_execution_configure":
		return c.ConfigureReviewExecution(ctx, in.key, in.execution)
	case "worker_retirement_read":
		return c.WorkerRetirement(ctx, in.id)
	case "worker_retire":
		return c.RetireWorker(ctx, in.key, in.id)
	case "worker_create":
		return c.CreateWorker(ctx, in.key, in.worker)
	case "project_credential_grant":
		return c.GrantProjectCredential(ctx, in.key, in.grant)
	case "project_credential_revoke":
		return c.RevokeProjectCredential(ctx, in.key, in.id)
	case "project_repository_set":
		return c.FollowProjectRepository(ctx, in.key, in.repository)
	case "project_credential_update":
		return c.UpdateProjectCredential(ctx, in.key, in.id, in.update)
	}
	return nil, invalidArguments()
}
func ownerManagementDefinitions() []definition {
	text := func(max int) map[string]any { return map[string]any{"type": "string", "maxLength": max} }
	integer := func(min, max int64) map[string]any {
		return map[string]any{"type": "integer", "minimum": min, "maximum": max}
	}
	strEnum := func(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }
	channels := map[string]any{"type": "array", "minItems": 1, "maxItems": 2, "uniqueItems": true, "items": strEnum("cli", "hosted")}
	permissions := map[string]any{"type": "array", "minItems": 1, "maxItems": 3, "uniqueItems": true, "items": strEnum("read", "write", "manage"), "contains": strEnum("read", "manage")}
	key := text(128)
	key["minLength"] = 1
	revision := integer(0, math.MaxInt64-1)
	var defs []definition
	add := func(name, desc string, props map[string]any, required ...string) {
		schema := map[string]any{"type": "object", "additionalProperties": false, "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		defs = append(defs, definition{name, desc, schema})
	}
	add("review_policy_read", "Read this project's current configured review requirements, policy revision and attribution; opt in to effective enrollment defaults. No source refresh or provider action.", map[string]any{"include_effective_round_defaults": map[string]any{"type": "boolean"}})
	roundBounds := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"minimum": integer(0, 1000), "maximum": integer(1, 1000)}, "required": []string{"minimum", "maximum"}}
	roundDefaults := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"hosted": roundBounds, "cli": roundBounds}, "required": []string{"hosted", "cli"}}
	tier := map[string]any{"type": "object", "additionalProperties": false,
		"properties": map[string]any{"max_files": integer(1, 100000), "cli_minimum": integer(0, 1000), "cli_maximum": integer(1, 1000), "hosted_minimum": integer(0, 1000), "hosted_maximum": integer(1, 1000)},
		"required":   []string{"max_files", "cli_minimum", "cli_maximum", "hosted_minimum", "hosted_maximum"}}
	tiers := map[string]any{"type": "array", "minItems": 3, "maxItems": 3, "items": tier}
	add("review_policy_configure", "Project manager: replace current review requirements with exact expected_revision and explicit key. max_review_files zero means no project ceiling; provider limits remain separate. Optional round_defaults sets hosted/cli minimum and maximum for newly initialized PR controls only; Optional round_size_tiers may replace (not combine with) flat round_defaults and requires an existing exact size observation. omission uses product defaults. Existing controls and taper are unchanged; no review request. See docs/review-round-controls.md.", map[string]any{"idempotency_key": key, "expected_revision": revision, "required_channels": channels, "paused_channels": map[string]any{"type": "array", "maxItems": 2, "uniqueItems": true, "items": strEnum("cli", "hosted")}, "max_review_files": integer(0, 100000), "round_defaults": roundDefaults, "round_size_tiers": tiers, "block_reviews_on_incoming_findings": map[string]any{"type": "boolean"}}, "idempotency_key", "expected_revision", "required_channels", "max_review_files", "paused_channels")
	add("review_execution_configure", "Project manager: full guarded replacement of existing capability selection, mode, ordered scheduling queue, channels and pause. Read current configuration and preserve fields outside the intended change. Preserve the current capability_id; capability installation and initial binding are instance-owned. Existing controls/history remain; this requests no review.", map[string]any{"idempotency_key": key, "expected_revision": revision, "capability_id": text(128), "mode": strEnum("independent", "stacked"), "queue_sort_mode": strEnum("auto", "manual"), "queue": map[string]any{"type": "array", "uniqueItems": true, "items": integer(1, 2147483647)}, "channels": channels, "paused": map[string]any{"type": "boolean"}}, "idempotency_key", "expected_revision", "capability_id", "mode", "queue", "channels", "paused")
	add("worker_retirement_read", "Read a worker retirement preview: unfinished assigned jobs, pending direct/assigned-job notes and unacknowledged messages, with total counts and up to 20 IDs each. Reassign/finish jobs, reassign/resolve notes and explicitly acknowledge messages first; no automatic changes. Preview is not a reservation.", map[string]any{"worker_id": text(128)}, "worker_id")
	add("worker_retire", "Project writer: retire one worker after atomic unfinished-job, pending-note and unacknowledged-message checks. One-way, preserves historical references; never reassigns work, acknowledges messages, deletes credentials or changes acting identity. Use retirement preview first. Exact-key replay is retained; no automatic mutation retry.", map[string]any{"worker_id": text(128), "idempotency_key": key}, "worker_id", "idempotency_key")
	add("worker_create", "Project writer: create one named worker in this bound project. Returns its ID; does not switch the acting worker, create credentials or start an agent.", map[string]any{"idempotency_key": key, "name": text(200)}, "idempotency_key", "name")
	digest := text(64)
	digest["pattern"] = "^[a-f0-9]{64}$"
	add("project_credential_grant", "Project manager: grant this project to a distinct non-admin credential using only its lowercase SHA-256 digest. Raw tokens never enter tool arguments/output; generate/store credentials privately through onboarding. manage implies read/write. A login with read and write needs connector_worker_id, the one worker it acts as, or any_worker:true to act as every worker. Explicit key; no other-project or instance authority.", map[string]any{"idempotency_key": key, "token_sha256": digest, "permissions": permissions, "connector_worker_id": text(128), "any_worker": map[string]any{"type": "boolean"}}, "idempotency_key", "token_sha256", "permissions")
	add("project_credential_revoke", "Project manager: revoke a known credential's access to this project only. Preserves its other-project grants; no token or acting identity change. Explicit key, original ID retained after unknown outcome.", map[string]any{"idempotency_key": key, "credential_id": text(128)}, "idempotency_key", "credential_id")
	add("project_credential_update", "Project manager: replace one existing non-admin credential's permissions in this project under an exact expected_permissions guard. Preserves credential, principal, token and worker binding; changes no other project. manage implies read/write. Giving a read-only login read and write needs connector_worker_id, the one worker it then acts as, or any_worker:true, unless it already names its workers. No hidden role or identity switching.", map[string]any{"idempotency_key": key, "credential_id": text(128), "expected_permissions": permissions, "permissions": permissions, "connector_worker_id": text(128), "any_worker": map[string]any{"type": "boolean"}}, "idempotency_key", "credential_id", "expected_permissions", "permissions")
	add("project_repository_set", "Project manager: record the bound repository new OWNER/NAME after GitHub transferred or renamed it. The server checks the immutable repository ID. Retain the original request and key after an unknown outcome.", map[string]any{"idempotency_key": key, "repository": text(140)}, "idempotency_key", "repository")
	target := text(128)
	target["description"] = "Optional: another project ID your credential manages (such as one just created), addressed without an acting worker. Omit for this project."
	workerList := map[string]any{"type": "array", "minItems": 1, "maxItems": 16, "uniqueItems": true, "items": text(128)}
	branch := text(200)
	branch["minLength"] = 1
	branchList := map[string]any{"type": "array", "maxItems": 10, "uniqueItems": true, "items": branch}
	add("project_create", "Project manager: register a GitHub repository as a new project with your own (non-connector) credential, which becomes its manager. Optional worker_name creates the first worker. One repository belongs to one project. See docs/project-lifecycle.md.", map[string]any{"idempotency_key": key, "name": text(200), "repository": text(140), "handle": text(63), "worker_name": text(200), "watched_branches": branchList}, "idempotency_key", "name", "repository")
	add("project_list", "List projects your credential can read (the instance administrator sees all). Archived projects are hidden unless include_archived. Continue with the returned cursor and the same archive filter.", map[string]any{"include_archived": map[string]any{"type": "boolean"}, "cursor": map[string]any{"type": "string", "maxLength": 4096}})
	add("project_archive", "Project manager: hide a project and make it read-only for everyone, keeping all data and its repository. project_restore undoes it.", map[string]any{"idempotency_key": key, "target_project": target}, "idempotency_key")
	add("project_delete", "Project manager: permanently delete a project and every record in it, freeing its repository. confirm_handle must equal the project's handle. The server snapshots the whole database first. The caller can retry the exact request after a lost response.", map[string]any{"idempotency_key": key, "confirm_handle": text(63), "target_project": target}, "idempotency_key", "confirm_handle")
	add("project_restore", "Project manager: make an archived project visible and writable again.", map[string]any{"idempotency_key": key, "target_project": target}, "idempotency_key")
	add("project_credentials_list", "Project manager: read one page of active credential grants. Use the returned cursor for more grants. With a credential_id, use its other_projects_cursor to read more shared projects.", map[string]any{"target_project": target, "cursor": map[string]any{"type": "string", "maxLength": 4096}, "credential_id": text(128)})
	add("project_credential_add", "Project manager: give an existing login or connector (including an OAuth app) access to this project, keeping its token. Allowed for your own credential or one in another project you manage. A connector needs worker_ids (or [\"*\"] for all workers); a personal login takes [\"*\"] for read and write, since it then acts as every worker here, and otherwise none.", map[string]any{"idempotency_key": key, "credential_id": text(128), "permissions": permissions, "worker_ids": workerList, "target_project": target}, "idempotency_key", "credential_id", "permissions")
	add("project_credential_label", "Project manager: set a display label (1-80 characters, empty clears it) on a login or connector that has access here, so it can be told apart in project_credentials_list. Shared across projects; grants nothing.", map[string]any{"idempotency_key": key, "credential_id": text(128), "label": text(80), "target_project": target}, "idempotency_key", "credential_id", "label")
	return defs
}
