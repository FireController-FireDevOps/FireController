package mcpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"math"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/FireController-FireDevOps/FireController/internal/workermodel"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

type ownerManagementInvocation struct {
	name, key, id         string
	project, cursor       string
	archived              bool
	effectiveReviewPolicy bool
	confirm               string
	create                client.CreateProjectRequest
	add                   client.AddProjectCredentialRequest
	execution             client.ConfigureReviewExecutionRequest
	settlement            client.SettleReviewAttemptRequest
	recovery              client.RecoverHostedReviewRequest
	unreadRelease         client.ReleaseUnreadHostedRequest
	ciPass                client.PassReviewCIRequest
	recordFix             client.FixReviewRecordRequest
	pull                  int64
	worker                client.CreateWorkerRequest
	workerType            client.SetWorkerTypeRequest
	rename                client.RenameWorkerRequest
	spawn                 workerspawn.Request
	grant                 client.GrantProjectCredentialRequest
	update                client.UpdateProjectCredentialRequest
	control               client.ReviewOperationControl
}

func ownerManagementTool(name string) bool {
	switch name {
	case "review_operation_control", "review_policy_read", "review_execution_configure", "review_attempt_settle", "review_hosted_recover", "review_hosted_release", "review_ci_pass", "review_record_holds", "review_record_fix", "worker_create", "worker_spawn", "worker_startup_receipt", "worker_retirement_read", "worker_retire", "worker_rename", "worker_type_set", "project_repository_set", "project_credential_grant", "project_credential_revoke", "project_credential_update", "project_list", "project_create", "project_archive", "project_restore", "project_delete", "project_credentials_list", "project_credential_add", "project_credential_label", "worker_restore", "worker_wake_location_clear", "project_watched_branches_read":
		return true
	}
	return false
}
func ownerManagementWrite(name string) bool {
	return ownerManagementTool(name) && name != "review_policy_read" && name != "review_record_holds" && name != "worker_retirement_read" && name != "project_list" && name != "project_credentials_list" && name != "project_watched_branches_read"
}
func ownerManagementDestructive(name string) bool {
	return ownerManagementWrite(name) && name != "worker_startup_receipt" && name != "worker_create" && name != "worker_rename" && name != "worker_type_set" && name != "project_credential_grant" && name != "project_create" && name != "project_credential_add" && name != "project_credential_label" && name != "project_restore" && name != "worker_restore"
}

// targetProjectTool lists tools that accept target_project: another project
// the same credential manages, addressed without an acting worker.
func targetProjectTool(name string) bool {
	switch name {
	case "review_execution_configure", "worker_create", "worker_retire", "worker_rename", "worker_type_set", "project_repository_set", "worker_restore", "project_credential_label", "project_credential_grant", "project_credential_revoke", "project_credential_update", "project_credential_add", "project_credentials_list", "project_archive", "project_restore", "project_delete", "project_watched_branches_read":
		return true
	}
	return false
}
func ownerDecode(raw json.RawMessage, out any, required ...string) bool {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if strictjson.Decode(raw, out) != nil {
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
	maxBytes := 32 << 10
	if name == "worker_spawn" {
		maxBytes = workerspawn.MaxRequestBytes + 1024
	}
	if len(raw) > maxBytes {
		return args, invalidArguments()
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
	if name == "review_record_holds" {
		var input struct {
			PullNumber int64 `json:"pull_number"`
		}
		if !ownerDecode(raw, &input) || input.PullNumber < 0 || input.PullNumber > 2147483647 {
			return args, invalidArguments()
		}
		in.pull = input.PullNumber
		args.ownerManagement = in
		return args, nil
	}
	if name == "review_policy_read" {
		var input struct {
			IncludeEffective bool `json:"include_effective_round_defaults"`
		}
		if !ownerDecode(raw, &input) {
			return args, invalidArguments()
		}
		in.effectiveReviewPolicy = input.IncludeEffective
		args.ownerManagement = in
		return args, nil
	}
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
	if name == "project_watched_branches_read" {
		var input struct {
			TargetProject string `json:"target_project"`
		}
		if !ownerDecode(raw, &input) || input.TargetProject != "" && !validID(input.TargetProject) {
			return args, invalidArguments()
		}
		in.project = input.TargetProject
		args.ownerManagement = in
		return args, nil
	}
	if strictjson.Validate(raw) != nil {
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
	if targetProjectTool(name) {
		if raw, ok := fields["target_project"]; ok {
			if json.Unmarshal(raw, &in.project) != nil || !validID(in.project) {
				return args, invalidArguments()
			}
			delete(fields, "target_project")
		}
	}
	idField := ""
	switch name {
	case "review_operation_control":
		idField = "operation_id"
	case "review_attempt_settle", "review_hosted_recover", "review_hosted_release":
		idField = "attempt_id"
	case "worker_startup_receipt":
		idField = "launch_id"
	case "worker_retire", "worker_rename", "worker_type_set", "worker_restore":
		idField = "worker_id"
	case "project_credential_add", "project_credential_label":
		idField = "credential_id"
	case "project_credential_revoke", "project_credential_update":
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
	case "review_operation_control":
		valid = ownerDecode(body, &in.control, "expected_revision", "action") && client.ValidateReviewOperationControl(in.id, in.control) == nil
	case "review_execution_configure":
		valid = ownerDecode(body, &in.execution, "expected_revision", "capability_id", "mode", "queue", "channels", "paused") && client.ValidateConfigureReviewExecution(in.execution) == nil
	case "review_attempt_settle":
		valid = ownerDecode(body, &in.settlement, "expected_revision", "expected_repository_id", "expected_head_sha", "expected_external_id", "external_action_stopped", "reason", "evidence_reference") && client.ValidateSettleReviewAttempt(in.id, in.settlement) == nil
	case "review_hosted_recover":
		valid = ownerDecode(body, &in.recovery, "expected_revision", "operation_id", "capability_id", "repository_id", "head_sha", "external_id", "capture_sha256") && client.ValidateRecoverHostedReview(in.id, in.recovery) == nil
	case "review_hosted_release":
		valid = ownerDecode(body, &in.unreadRelease, "expected_revision", "operation_id", "reason") && client.ValidateReleaseUnreadHosted(in.id, in.unreadRelease) == nil
	case "review_ci_pass":
		valid = ownerDecode(body, &in.ciPass, "pull_number", "head_sha", "reason") && client.ValidatePassReviewCI(in.ciPass) == nil
	case "review_record_fix":
		valid = ownerDecode(body, &in.recordFix, "pull_number", "token", "action", "reason") && client.ValidateFixReviewRecord(in.recordFix) == nil
	case "worker_spawn":
		if _, supplied := fields["cwd"]; supplied {
			return args, &Diagnostic{
				Code:    "invalid_arguments",
				Message: "The launch host selects the configured checkout for this project.",
				Action:  "Remove cwd and call again. No request was sent.",
				Details: map[string]any{"field": "cwd", "reason": "undeclared_field"},
			}
		}
		var settings workerspawn.Request
		_ = json.Unmarshal(body, &settings)
		if field, missing := settings.MissingSettings(); missing != "" {
			return args, &Diagnostic{
				Code:    "invalid_arguments",
				Message: missing,
				Action:  "Add " + field + " and call again. No request was sent.",
				Details: map[string]any{"field": field, "reason": "missing_field"},
			}
		}
		valid = ownerDecode(body, &in.spawn, "name", "role_brief", "host", "kind", "model", "effort", "worker_type") && in.spawn.Valid()
	case "worker_rename":
		valid = ownerDecode(body, &in.rename, "expected_name", "name") && client.ValidateRenameWorker(in.rename) == nil
	case "project_repository_set":
		var input struct {
			Repository string `json:"repository"`
		}
		valid = ownerDecode(body, &input, "repository") && client.ValidateRepositoryName(input.Repository) == nil
		in.confirm = input.Repository
	case "worker_type_set":
		valid = ownerDecode(body, &in.workerType, "worker_type", "expected_worker_type") && client.ValidateSetWorkerType(in.workerType) == nil
	case "worker_create":
		_ = json.Unmarshal(body, &in.worker)
		if !workermodel.ValidType(in.worker.WorkerType) {
			return args, &Diagnostic{Code: "invalid_arguments", Message: workermodel.TypeRequired, Action: "Supply worker_type and call again. No request was sent."}
		}
		valid = ownerDecode(body, &in.worker, "name", "worker_type") && client.ValidateCreateWorker(in.worker) == nil
	case "project_credential_grant":
		valid = ownerDecode(body, &in.grant, "token_sha256", "permissions") && (fields["connector_worker_id"] == nil || validID(in.grant.ConnectorWorkerID)) && client.ValidateGrantProjectCredential(in.grant) == nil
	case "worker_startup_receipt", "worker_retire", "project_credential_revoke", "worker_restore", "project_archive", "project_restore":
		valid = ownerDecode(body, &struct{}{})
	case "project_create":
		valid = ownerDecode(body, &in.create, "name", "repository") && client.ValidateCreateProject(in.create) == nil
	case "project_delete":
		var input struct {
			ConfirmHandle string `json:"confirm_handle"`
		}
		valid = ownerDecode(body, &input, "confirm_handle") && input.ConfirmHandle != ""
		in.confirm = input.ConfirmHandle
	case "project_credential_label":
		var input struct {
			Label string `json:"label"`
		}
		valid = ownerDecode(body, &input, "label") && client.ValidateCredentialLabel(in.id, input.Label) == nil
		in.confirm = input.Label
	case "project_credential_add":
		valid = ownerDecode(body, &in.add, "permissions") && client.ValidateAddProjectCredential(in.id, in.add) == nil
	case "worker_wake_location_clear":
		var input struct {
			WorkerID string `json:"worker_id"`
		}
		valid = ownerDecode(body, &input) && (input.WorkerID == "" || validID(input.WorkerID))
		in.id = input.WorkerID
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
	case "project_archive":
		return c.ArchiveProject(ctx, in.key)
	case "project_restore":
		return c.RestoreProject(ctx, in.key)
	case "project_delete":
		return c.DeleteProject(ctx, in.key, in.confirm)
	case "project_credentials_list":
		return c.ProjectCredentialPage(ctx, in.id, in.cursor)
	case "project_watched_branches_read":
		return c.WatchedBranches(ctx)
	case "project_credential_add":
		return c.AddProjectCredential(ctx, in.key, in.id, in.add)
	case "project_credential_label":
		return c.LabelProjectCredential(ctx, in.key, in.id, in.confirm)
	case "worker_restore":
		return c.RestoreWorker(ctx, in.key, in.id)
	case "worker_wake_location_clear":
		if in.id != "" {
			return c.ClearWakeLocation(ctx, in.key, in.id)
		}
		return c.ClearWakeLocation(ctx, in.key)
	case "review_operation_control":
		return c.ControlReviewOperation(ctx, in.key, in.id, in.control)
	case "review_policy_read":
		if in.effectiveReviewPolicy {
			return c.ReadEffectiveReviewPolicy(ctx)
		}
		return c.ReviewPolicy(ctx)
	case "review_execution_configure":
		return c.ConfigureReviewExecution(ctx, in.key, in.execution)
	case "review_attempt_settle":
		return c.SettleReviewAttempt(ctx, in.key, in.id, in.settlement)
	case "review_hosted_recover":
		return c.RecoverHostedReview(ctx, in.key, in.id, in.recovery)
	case "review_hosted_release":
		return c.ReleaseUnreadHosted(ctx, in.key, in.id, in.unreadRelease)
	case "review_ci_pass":
		return c.PassReviewCI(ctx, in.key, in.ciPass)
	case "review_record_holds":
		return c.ReviewRecordHolds(ctx, in.pull)
	case "review_record_fix":
		return c.FixReviewRecord(ctx, in.key, in.recordFix)
	case "worker_retirement_read":
		return c.WorkerRetirement(ctx, in.id)
	case "worker_retire":
		return c.RetireWorker(ctx, in.key, in.id)
	case "worker_spawn":
		return c.SpawnWorker(ctx, in.key, in.spawn)
	case "worker_startup_receipt":
		return c.WorkerStartupReceipt(ctx, in.key, in.id)
	case "worker_type_set":
		return c.SetWorkerType(ctx, in.key, in.id, in.workerType)
	case "worker_rename":
		return c.RenameWorker(ctx, in.key, in.id, in.rename)
	case "project_repository_set":
		return c.FollowProjectRepository(ctx, in.key, in.confirm)
	case "worker_create":
		return c.CreateWorker(ctx, in.key, in.worker)
	case "project_credential_grant":
		return c.GrantProjectCredential(ctx, in.key, in.grant)
	case "project_credential_revoke":
		return c.RevokeProjectCredential(ctx, in.key, in.id)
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
	sha := text(40)
	sha["pattern"] = "^[a-f0-9]{40}$"
	var defs []definition
	add := func(name, desc string, props map[string]any, required ...string) {
		schema := map[string]any{"type": "object", "additionalProperties": false, "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		defs = append(defs, definition{name, desc, schema})
	}
	operationID := prefixedID("review_operation_")
	add("review_operation_control", "Project writer: abandon_reply_wait ends the automatic CodeRabbit reply recheck of a held hosted_allowance_reply_pending operation so one fresh request can post a new query; the operation and its revision stay unchanged. Otherwise pause, resume or cancel only a queued undispatched operation using its current revision and an explicit key. Pause preserves the retry deadline; resume retries this same operation when due. Cancel withdraws intent, never an issued provider request. Posting/active/uncertain work refuses. No changes to grants, taper, findings or project pause. Pause/resume cannot edit head or out-of-order intent. For an authorized comparison/order change, cancel while still queued with current guards; after success, use a fresh current-head/config request/key. Respect any known cooldown because a replacement does not inherit the canceled timer. allow_out_of_order bypasses predecessor dependencies only, not earlier queued Hosted priority. Held target_changed needs a qualified current open comparison and fresh authorized request/key, respecting known cooldowns.", map[string]any{"operation_id": operationID, "expected_revision": integer(1, math.MaxInt64-1), "action": strEnum("pause", "resume", "cancel", "abandon_reply_wait"), "idempotency_key": key}, "operation_id", "expected_revision", "action", "idempotency_key")
	add("review_policy_read", "Read project review policy: required channels, file ceiling, default Hosted/CLI round ranges and policy revision. Change it with setting_set settings.review.required_channels, .max_files, .block_on_incoming_findings, .round_defaults or .round_size_tiers. Set include_effective_round_defaults=true to read current effective tiers, fallback or fixed defaults. Existing PR/channel controls use review_rounds_read. No source refresh or provider action.", map[string]any{"include_effective_round_defaults": map[string]any{"type": "boolean"}})
	add("review_execution_configure", "Project writer: set up review execution or change its capability selection and ordered queue. Mode, channels, pause and queue sorting are settings: change them with setting_set settings.review.mode, .channels, .paused and .queue_sort; this call refuses to change them on a configured project, so send their current values. Preserve the current capability_id; capability installation and initial binding are instance-owned. Existing controls/history remain; this requests no review.", map[string]any{"idempotency_key": key, "expected_revision": revision, "capability_id": text(128), "mode": strEnum("independent", "stacked"), "queue": map[string]any{"type": "array", "uniqueItems": true, "items": integer(1, 2147483647)}, "channels": channels, "paused": map[string]any{"type": "boolean"}}, "idempotency_key", "expected_revision", "capability_id", "mode", "queue", "channels", "paused")
	add("review_attempt_settle", "Project writer: settle eligible attempts with a verified external stop (external_action_stopped:true), or explicitly abandon a confirmed issued pending Hosted request without claiming it stopped (false). The server checks eligibility. Read review_operation_read with its default compact view for attempt_id and settlement_target; use attempt_revision as expected_revision. These guard facts prove neither eligibility nor termination. Preserve exact guards and explicit reason/evidence. Local settlement does not stop a provider, invent evidence, automatically retry, award completion credit or request another review. Preserve original history and trigger identity for late-result pickup.", map[string]any{"idempotency_key": key, "attempt_id": text(128), "expected_revision": integer(1, math.MaxInt64-1), "expected_repository_id": integer(1, math.MaxInt64), "expected_head_sha": sha, "expected_external_id": text(128), "external_action_stopped": map[string]any{"type": "boolean", "description": "Required explicit choice: true asserts an independently verified external stop; false requests operator abandonment only for a confirmed issued pending Hosted request and makes no stop claim."}, "reason": text(1024), "evidence_reference": text(1024)}, "idempotency_key", "attempt_id", "expected_revision", "expected_repository_id", "expected_head_sha", "expected_external_id", "external_action_stopped", "reason", "evidence_reference")
	digest := text(64)
	digest["pattern"] = "^[a-f0-9]{64}$"
	add("review_hosted_recover", "Project writer: recover an original Hosted result from the unchanged capture of an audited incomplete release. Read review_operation_read and use its attempt_id and hosted_recovery_target. This uses retained evidence and starts no provider work. Use the original key after an unknown outcome.", map[string]any{"idempotency_key": key, "attempt_id": text(128), "expected_revision": integer(3, math.MaxInt64-1), "operation_id": operationID, "capability_id": text(128), "repository_id": integer(1, math.MaxInt64), "head_sha": sha, "external_id": text(128), "capture_sha256": digest}, "idempotency_key", "attempt_id", "expected_revision", "operation_id", "capability_id", "repository_id", "head_sha", "external_id", "capture_sha256")
	add("review_hosted_release", "Project writer: release the Hosted lane hold of a finished Hosted review that could not be imported (failed / hosted_finished_incomplete) without recovering it, or the merge hold of a completed one with findings that could not be read (hosted_findings_missing). Prefer review_hosted_recover whenever review_operation_read shows a hosted_recovery_target that decodes. Use the operation's attempt_id and the attempt revision as expected_revision, with a reason that is kept. The findings stay unread; no provider work. Use the original key after an unknown outcome.", map[string]any{"idempotency_key": key, "attempt_id": text(128), "expected_revision": integer(3, math.MaxInt64-1), "operation_id": operationID, "reason": text(1024)}, "idempotency_key", "attempt_id", "expected_revision", "operation_id", "reason")
	add("review_ci_pass", "Project coordinator only: let the merge gate pass one PR at one exact commit while FireController cannot read its CI (alert ci_read_failed). First check on GitHub that every required check passed on that commit, and say so in reason. CI that can be read still decides: a failed, running or missing check holds the PR. Reviews still count, and a new commit needs a new pass. The gate posts within about 3 minutes. The user is told each time. Use the original key after an unknown outcome.", map[string]any{"idempotency_key": key, "pull_number": integer(1, 2147483647), "head_sha": sha, "reason": text(1024)}, "idempotency_key", "pull_number", "head_sha", "reason")
	add("review_record_holds", "Read what is held because a saved review record can't be read, for one PR (pull_number) or the whole project: the problem, and each choice with what it does and may cost. An item with settles_by_itself needs nobody. No provider work.", map[string]any{"pull_number": integer(0, 2147483647)})
	add("review_record_fix", "Project coordinator or manager only: take one choice from review_record_holds. Copy its pull_number (0 for the project's settings), token and action, with a reason that is kept. reviews_left goes with set_reviews_left only. The damaged record is kept aside. Refused when the record has changed; read the holds again then. Use the original key after an unknown outcome.", map[string]any{"idempotency_key": key, "pull_number": integer(0, 2147483647), "token": digest, "action": strEnum("treat_as_ended", "set_reviews_left", "keep_paused", "resume", "findings_checked", "save_settings"), "reason": text(1024), "reviews_left": integer(0, 1000)}, "idempotency_key", "pull_number", "token", "action", "reason")
	add("worker_retirement_read", "Read a worker retirement preview: unfinished jobs and pending notes block retirement. Unacknowledged messages will be forwarded. Returns exact counts and up to 20 IDs per group.", map[string]any{"worker_id": text(128)}, "worker_id")
	add("worker_retire", "Project writer. Preview first. Rechecks jobs and notes, forwards messages to actor or coordinator. Reuse key if uncertain. PC wake helper archives unshared host-wake Codex chats and restores its archives on same-claim restore. Other registered chats prompt the coordinator.", map[string]any{"worker_id": text(128), "idempotency_key": key}, "worker_id", "idempotency_key")
	add("worker_startup_receipt", "Confirm that your spawned worker started after claiming its wake location on the launch host. Use the launch ID and an explicit idempotency key.", map[string]any{"launch_id": text(128), "idempotency_key": key}, "launch_id", "idempotency_key")
	spawnModel := text(128)
	spawnModel["minLength"] = 1
	spawnModel["description"] = "Required: the model the new chat runs on, passed to the runtime exactly as given. There is no default. Use the model the requester asked for."
	spawnEffort := text(32)
	spawnEffort["minLength"] = 1
	spawnEffort["description"] = "Required: the reasoning effort for the new chat, passed to the runtime exactly as given. There is no default. Send not_applicable only for a model without effort levels."
	add("worker_spawn", "Project writer: create a worker, set its role, assign an active job and queue its first Codex or Claude Code chat in the project checkout configured on the host. Choose by task difficulty first. Compare remaining usage, age and reset times on the host with health_computers_list. Always name the model and effort. Supply job_id with expected_revision, or title with brief. Replay the exact request and key for the latest launch state, chat ID and the started_model and started_effort the runtime reported.", map[string]any{
		"idempotency_key": key, "name": text(200), "worker_type": strEnum(workermodel.Temporary, workermodel.Permanent), "role_brief": text(workerspawn.MaxRoleBrief),
		"job_id": text(128), "expected_revision": integer(1, math.MaxInt64-1), "title": text(240), "brief": text(workerspawn.MaxJobBrief),
		"host": text(253), "kind": strEnum("codex", "claude"), "model": spawnModel, "effort": spawnEffort,
		"permission_mode": strEnum("default", "acceptEdits", "plan", "dontAsk", "auto"), "extra_instructions": text(workerspawn.MaxExtraInstructions), "show_visitors": showVisitorsSchema(),
	}, "idempotency_key", "name", "worker_type", "role_brief", "host", "kind", "model", "effort")

	add("worker_create", "Project writer: create one named worker in this bound project. Returns its ID; does not switch the acting worker, create credentials or start an agent.", map[string]any{"idempotency_key": key, "name": text(200), "worker_type": strEnum(workermodel.Temporary, workermodel.Permanent)}, "idempotency_key", "name", "worker_type")
	add("worker_type_set", "Project writer: set a worker to temporary or permanent. Supply its current type, or an empty expected_worker_type for an existing untyped worker.", map[string]any{"idempotency_key": key, "worker_id": text(128), "worker_type": strEnum(workermodel.Temporary, workermodel.Permanent), "expected_worker_type": strEnum("", workermodel.Temporary, workermodel.Permanent)}, "idempotency_key", "worker_id", "worker_type", "expected_worker_type")
	add("worker_rename", "Project writer: rename a worker. expected_name must be its current name. The worker keeps its ID, jobs, messages and credentials.", map[string]any{"idempotency_key": key, "worker_id": text(128), "expected_name": text(200), "name": text(200)}, "idempotency_key", "worker_id", "expected_name", "name")
	add("project_credential_grant", "Project manager: grant this project to a distinct non-admin credential using only its lowercase SHA-256 digest. Raw tokens never enter tool arguments/output; generate/store credentials privately through onboarding. manage implies read/write. A login with read and write needs connector_worker_id, the one worker it acts as, or any_worker:true to act as every worker. Explicit key; no other-project or instance authority.", map[string]any{"idempotency_key": key, "token_sha256": digest, "permissions": permissions, "connector_worker_id": text(128), "any_worker": map[string]any{"type": "boolean"}}, "idempotency_key", "token_sha256", "permissions")
	target := text(128)
	target["description"] = "Optional: another project ID your credential manages (such as one just created), addressed without an acting worker. Omit for this project."
	branch := text(200)
	branch["minLength"] = 1
	branchList := map[string]any{"type": "array", "maxItems": 10, "uniqueItems": true, "items": branch}
	workerList := map[string]any{"type": "array", "minItems": 1, "maxItems": 16, "uniqueItems": true, "items": text(128)}
	add("project_list", "List projects your credential can read (the instance administrator sees all). Archived projects are hidden unless include_archived. Continue with the returned cursor and the same archive filter.", map[string]any{"include_archived": map[string]any{"type": "boolean"}, "cursor": map[string]any{"type": "string", "maxLength": 4096}})
	add("project_create", "Project manager: register a GitHub repository as a new project with your own (non-connector) credential, which becomes its manager. Optional worker_name with worker_type creates the first worker. One repository belongs to one project. See docs/project-lifecycle.md.", map[string]any{"idempotency_key": key, "name": text(200), "repository": text(140), "handle": text(63), "worker_name": text(200), "worker_type": strEnum(workermodel.Temporary, workermodel.Permanent), "watched_branches": branchList}, "idempotency_key", "name", "repository")
	add("project_watched_branches_read", "Read this project's watched branches: the branches whose head CI the instance health monitor watches, with the revision to pass when replacing them.", map[string]any{"target_project": target})
	add("project_repository_set", "Project manager: record the repository's new OWNER/NAME after GitHub transferred or renamed it. The server checks the immutable repository ID. Retain the original request and key after an unknown outcome.", map[string]any{"idempotency_key": key, "repository": text(140), "target_project": target}, "idempotency_key", "repository")
	add("project_archive", "Project manager: hide a project and make it read-only for everyone, keeping all data and its repository. project_restore undoes it.", map[string]any{"idempotency_key": key, "target_project": target}, "idempotency_key")
	add("project_restore", "Project manager: make an archived project visible and writable again.", map[string]any{"idempotency_key": key, "target_project": target}, "idempotency_key")
	add("project_delete", "Project manager: permanently delete a project and every record in it, freeing its repository. confirm_handle must equal the project's handle. The server snapshots the whole database first. Credentials left with no project are revoked.", map[string]any{"idempotency_key": key, "confirm_handle": text(63), "target_project": target}, "idempotency_key", "confirm_handle")
	add("project_credentials_list", "Project manager: read one page of active credential grants. Use the returned cursor for more grants. With a credential_id, use its other_projects_cursor to read more shared projects.", map[string]any{"target_project": target, "cursor": map[string]any{"type": "string", "maxLength": 4096}, "credential_id": text(128)})
	add("project_credential_add", "Project manager: give an existing login or connector (including an OAuth app) access to this project, keeping its token. Allowed for your own credential or one in another project you manage. A connector needs worker_ids (or [\"*\"] for all workers); a personal login takes [\"*\"] for read and write, since it then acts as every worker here, and otherwise none.", map[string]any{"idempotency_key": key, "credential_id": text(128), "permissions": permissions, "worker_ids": workerList, "target_project": target}, "idempotency_key", "credential_id", "permissions")
	add("project_credential_label", "Project manager: set a display label (1-80 characters, empty clears it) on a login or connector that has access here, so it can be told apart in project_credentials_list. Shared across projects; grants nothing.", map[string]any{"idempotency_key": key, "credential_id": text(128), "label": text(80), "target_project": target}, "idempotency_key", "credential_id", "label")
	add("worker_restore", "Project writer: undo a worker retirement if no active worker has its name.", map[string]any{"idempotency_key": key, "worker_id": text(128), "target_project": target}, "idempotency_key", "worker_id")
	add("worker_wake_location_clear", "Project writer: remove a worker's wake claim (default: the acting worker) so wakes stop until the next claim.", map[string]any{"idempotency_key": key, "worker_id": text(128)}, "idempotency_key")
	add("project_credential_revoke", "Project manager: revoke a known credential's access to this project only. Preserves its other-project grants; no token or acting identity change. Explicit key, original ID retained after unknown outcome.", map[string]any{"idempotency_key": key, "credential_id": text(128)}, "idempotency_key", "credential_id")
	add("project_credential_update", "Project manager: replace one existing non-admin credential's permissions in this project under an exact expected_permissions guard. Preserves credential, principal, token and worker binding; changes no other project. manage implies read/write. Giving a read-only login read and write needs connector_worker_id, the one worker it then acts as, or any_worker:true, unless it already names its workers. No hidden role or identity switching.", map[string]any{"idempotency_key": key, "credential_id": text(128), "expected_permissions": permissions, "permissions": permissions, "connector_worker_id": text(128), "any_worker": map[string]any{"type": "boolean"}}, "idempotency_key", "credential_id", "expected_permissions", "permissions")
	for _, d := range defs {
		if targetProjectTool(d.name) {
			props := d.schema["properties"].(map[string]any)
			if _, ok := props["target_project"]; !ok {
				props["target_project"] = target
			}
		}
	}
	return defs
}
