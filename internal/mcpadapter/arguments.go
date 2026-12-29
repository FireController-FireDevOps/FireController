package mcpadapter

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

type workersInput struct {
	Limit          *int   `json:"limit,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
	IncludeRetired bool   `json:"include_retired,omitempty"`
}
type pageInput struct {
	Limit  *int   `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}
type jobsInput struct {
	Limit    *int   `json:"limit,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
	WorkerID string `json:"worker_id,omitempty"`
	Status   string `json:"status,omitempty"`
}
type assignedInput struct {
	Limit  *int   `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
	Status string `json:"status,omitempty"`
}
type jobReadInput struct {
	JobID           string `json:"job_id"`
	IncludeBlockers bool   `json:"include_blockers,omitempty"`
}
type jobInput struct {
	JobID string `json:"job_id"`
}
type historyInput struct {
	Revision *int64 `json:"revision,omitempty"`
	JobID    string `json:"job_id"`
	Limit    *int   `json:"limit,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
}
type messageReadInput struct {
	MessageID string `json:"message_id"`
}

type inboxInput struct {
	WorkerID        string `json:"worker_id,omitempty"`
	Limit           *int   `json:"limit,omitempty"`
	Cursor          string `json:"cursor,omitempty"`
	Unread          bool   `json:"unread,omitempty"`
	Newest          bool   `json:"newest,omitempty"`
	Unacknowledged  bool   `json:"unacknowledged,omitempty"`
	Attention       bool   `json:"attention,omitempty"`
	AssignmentAfter string `json:"assignment_after,omitempty"`
}
type inboxEventsInput struct {
	Cursor             string `json:"cursor"`
	Limit              *int   `json:"limit,omitempty"`
	WaitMS             *int   `json:"wait_ms,omitempty"`
	IncludeAssignments bool   `json:"include_assignments,omitempty"`
}
type threadInput struct {
	ConversationID string `json:"conversation_id"`
	Limit          *int   `json:"limit,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
}

func invalidArguments() *Diagnostic {
	return diagnostic("invalid_arguments", "Use only the declared tool fields with valid bounded values and required keys or revisions.", "Check this tool's input schema; the startup binding cannot be overridden.")
}

// Admit the same bounded encoded job PATCH as the typed parser, plus its
// tool selectors and key. The previous field-sum estimate omitted fully
// escaped typed wait text/reason when combined with a brief, progress,
// and what_changed. Field and combined PATCH validation remain unchanged.
const maxJobEditArguments = client.JobPatchMaxEncodedBytes + 1024

func parseArguments(name string, data json.RawMessage) (arguments, error) {
	switch name {
	case "fleet_wake_report":
		return fleetWakeReportArguments(data)
	case pagePictureTool:
		return pagePictureArguments(data)
	case "actions_liveness_read":
		return actionsDiagnosticArguments(data)
	case "actions_run_read":
		return actionsRunDiagnosticArguments(data)
	case "review_lane_diagnostic", "review_selection_decision_history":
		return reviewLaneAuditArguments(name, data)
	case "review_activity_read":
		return reviewActivityArguments(data)
	case "review_deferred_list":
		return reviewDeferredArguments(data)
	case "actions_job_log_read":
		return actionsJobLogArguments(data)
	}
	if name == "wait_for_ci" {
		return ciWatchArguments(data)
	}
	var args arguments
	if len(data) == 0 {
		data = []byte("{}")
	}
	bound := 16 << 10
	if name == "project_search" {
		bound = maxSearchArguments
	}
	if mutationTool(name) {
		bound = 256 << 10
	}
	if name == "job_update" {
		// Tool selectors and key sit outside the public PATCH body.
		bound = maxJobEditArguments
	}
	if name == "review_queue_edit" {
		bound = (256 << 10) + 1024
	}
	if len(data) > bound || strictjson.Validate(data) != nil {
		return args, invalidArguments()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return args, invalidArguments()
	}
	if name == "job_update" {
		// The patch decoder rejects null members and can identify the field.
		return jobProgressArguments(name, data)
	}
	for _, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return args, invalidArguments()
		}
	}
	if name == "review_queue_edit" {
		return queueEditArguments(data)
	}
	if queueChangeTool(name) {
		return queueChangeArguments(name, data)
	}
	if name == "review_start" || name == "review_selection_read" {
		return reviewRunArguments(name, data)
	}
	if name == "review_operations_list" {
		return operationListArguments(data)
	}
	if name == "review_operation_control" {
		return operationControlArguments(data)
	}
	if name == "review_operation_read" {
		input, err := operationStatusArguments(data)
		if err != nil {
			return args, err
		}
		args.operationStatus, args.reviewSourceWait = input, input.WaitSeconds
		return args, nil
	}
	if checkpointTool(name) {
		return checkpointArguments(name, data)
	}
	if primaryJobTool(name) {
		return primaryJobArguments(name, data)
	}
	if name == "project_search" {
		return searchArguments(data)
	}
	if name == "job_changes_list" {
		return jobChangesArguments(data)
	}
	if name == "job_summary_read" || name == "job_summary_set" {
		return jobSummaryArguments(name, data)
	}
	if jobProgressTool(name) {
		return jobProgressArguments(name, data)
	}
	if reviewControlTool(name) {
		return reviewControlArguments(name, data)
	}
	if mutationTool(name) {
		return mutationArguments(name, data)
	}
	if reviewTool(name) {
		return reviewArguments(name, data, fields)
	}
	var limit *int
	var waitMS *int
	var dst any
	switch name {
	case "context", "doctor", "presentation_read":
		dst = &struct{}{}
	case "workers_list":
		dst = new(workersInput)
	case "jobs_list":
		dst = new(jobsInput)
	case "jobs_assigned":
		dst = new(assignedInput)
	case "job_read":
		dst = new(jobReadInput)
	case "job_status_read":
		return jobStatusArguments(data)
	case "job_revision_read":
		return jobRevisionArguments(data)
	case "inbox_message_read", "inbox_delivery_read":
		dst = new(messageReadInput)
	case "job_history":
		dst = new(historyInput)
	case "inbox_list", "outbox_list":
		dst = new(inboxInput)
	case "inbox_snapshot":
		dst = new(inboxInput)
	case "inbox_events":
		dst = new(inboxEventsInput)
	case "inbox_thread":
		dst = new(threadInput)
	default:
		return args, invalidArguments()
	}
	if strictjson.Decode(data, dst) != nil {
		return args, invalidArguments()
	}
	switch v := dst.(type) {
	case *workersInput:
		limit, args.cursor, args.includeRetired = v.Limit, v.Cursor, v.IncludeRetired
	case *pageInput:
		limit, args.cursor = v.Limit, v.Cursor
	case *jobsInput:
		limit, args.cursor, args.worker, args.status = v.Limit, v.Cursor, v.WorkerID, v.Status
	case *assignedInput:
		limit, args.cursor, args.status = v.Limit, v.Cursor, v.Status
	case *jobReadInput:
		args.id, args.includeBlockers = v.JobID, v.IncludeBlockers
	case *messageReadInput:
		args.id = v.MessageID
	case *historyInput:
		limit, args.cursor, args.id = v.Limit, v.Cursor, v.JobID
		if v.Revision != nil {
			if *v.Revision < 1 || v.Limit != nil || fields["cursor"] != nil {
				return args, invalidArguments()
			}
			args.jobRevision = *v.Revision
		}
	case *inboxInput:
		if _, present := fields["assignment_after"]; present {
			if name != "inbox_snapshot" || fields["cursor"] != nil || !validEventCursor(v.AssignmentAfter) {
				return args, invalidArguments()
			}
			args.assignmentAfter = v.AssignmentAfter
		}
		if name != "inbox_list" && (fields["worker_id"] != nil || fields["attention"] != nil) {
			return args, invalidArguments()
		}
		args.worker, args.attention, args.newest = v.WorkerID, v.Attention, v.Newest
		limit, args.cursor, args.unread, args.unack = v.Limit, v.Cursor, v.Unread, v.Unacknowledged
	case *inboxEventsInput:
		limit, args.cursor, waitMS = v.Limit, v.Cursor, v.WaitMS
		args.assignments = v.IncludeAssignments
	case *threadInput:
		limit, args.cursor, args.id = v.Limit, v.Cursor, v.ConversationID
	}
	if limit != nil {
		if *limit < 1 || *limit > 100 {
			return args, invalidArguments()
		}
		args.limit = *limit
	}
	if _, ok := fields["cursor"]; ok {
		if args.cursor == "" || len(args.cursor) > 4096 || !utf8.ValidString(args.cursor) {
			return args, invalidArguments()
		}
	}
	if name == "inbox_events" {
		if _, ok := fields["cursor"]; !ok || !validEventCursor(args.cursor) {
			return args, invalidArguments()
		}
		if waitMS != nil {
			if *waitMS < 0 || *waitMS > 4000 {
				return args, invalidArguments()
			}
			args.waitMS = *waitMS
		}
	}
	if _, ok := fields["worker_id"]; ok && !validID(args.worker) {
		return args, invalidArguments()
	}
	if _, ok := fields["status"]; ok && !validStatus(args.status) {
		return args, invalidArguments()
	}
	if name == "job_read" || name == "job_history" || name == "inbox_thread" || name == "inbox_message_read" || name == "inbox_delivery_read" {
		if !validID(args.id) {
			return args, invalidArguments()
		}
	}
	return args, nil
}

func mutationTool(name string) bool {
	if name == "review_start" {
		return true
	}
	if name == "job_primary_replace" || name == "job_update" || name == "job_checklist_replace" || name == "job_summary_set" || name == "job_checklist_item_update" {
		return true
	}
	switch name {
	case "review_checkpoint_publish", "review_checkpoint_recover", "review_finding_route", "review_route_decide", "review_route_fix", "jobs_create", "inbox_send", "inbox_seen", "inbox_ack", "review_finding_decide", "review_finding_fix", "review_source_finalize":
		return true
	}
	return false
}

func validKey(value string) bool {
	return client.ValidMutationKey(value)
}
func validStatus(value string) bool {
	return client.ValidStatus(value)
}
func validTitle(value string) bool {
	return value != "" && utf8.ValidString(value) && len(value) <= 240
}

// These transport guards run before client construction. The typed client and
// service still own authorization, normalization, receipts and mutation rules.
func mutationArguments(name string, data json.RawMessage) (arguments, error) {
	var args arguments
	switch name {
	case "jobs_create":
		var input struct {
			Key    string `json:"idempotency_key"`
			Title  string `json:"title"`
			Brief  string `json:"brief,omitempty"`
			Worker string `json:"worker_id,omitempty"`
			Status string `json:"status,omitempty"`
		}
		if strictjson.Decode(data, &input) != nil {
			return args, invalidArguments()
		}
		input.Title = strings.TrimSpace(input.Title)
		input.Worker = strings.TrimSpace(input.Worker)
		if input.Status == "" {
			input.Status = "active"
		}
		if !validTitle(input.Title) || !utf8.ValidString(input.Brief) || len(input.Brief) > 32<<10 || input.Worker != "" && !validID(input.Worker) || !validStatus(input.Status) {
			return args, invalidArguments()
		}
		args.key = input.Key
		args.create = client.CreateJobRequest{Title: input.Title, Brief: input.Brief, WorkerID: input.Worker, Status: input.Status}
	case "inbox_send":
		var input struct {
			Key       string `json:"idempotency_key"`
			Recipient string `json:"recipient_worker_id"`
			Body      string `json:"body"`
			Reply     string `json:"reply_to_message_id,omitempty"`
		}
		if strictjson.Decode(data, &input) != nil || !client.ValidMessageRecipient(input.Recipient) || input.Reply != "" && !validID(input.Reply) || !utf8.ValidString(input.Body) || strings.TrimSpace(input.Body) == "" || len(input.Body) > 16<<10 {
			return args, invalidArguments()
		}
		args.key = input.Key
		args.send = client.SendMessageRequest{RecipientWorkerID: input.Recipient, Body: input.Body, ReplyToMessageID: input.Reply}
	case "inbox_ack":
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) != nil {
			return args, invalidArguments()
		}
		if v, ok := fields["worker_id"]; ok {
			var id string
			if json.Unmarshal(v, &id) != nil || !validID(id) {
				return args, invalidArguments()
			}
		}
		var input struct {
			Key    string `json:"idempotency_key"`
			ID     string `json:"message_id"`
			Worker string `json:"worker_id,omitempty"`
		}
		if strictjson.Decode(data, &input) != nil || !validKey(input.Key) || !validID(input.ID) || input.Worker != "" && !validID(input.Worker) {
			return args, invalidArguments()
		}
		args.key, args.id, args.worker = input.Key, input.ID, input.Worker
		return args, nil
	case "inbox_seen":
		var input struct {
			Key string `json:"idempotency_key"`
			ID  string `json:"message_id"`
		}
		if strictjson.Decode(data, &input) != nil || !validID(input.ID) {
			return args, invalidArguments()
		}
		args.key = input.Key
		args.id = input.ID
	}
	if !validKey(args.key) {
		return args, invalidArguments()
	}
	return args, nil
}
func validID(value string) bool {
	return client.ValidID(value)
}

func validEventCursor(value string) bool {
	if value == "" || len(value) > 4096 || !utf8.ValidString(value) || value != strings.TrimSpace(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func toolDefinitions() []definition {
	limit := map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "Items in this explicit page; omission uses the service default."}
	cursor := map[string]any{"type": "string", "minLength": 1, "maxLength": 4096, "description": "Continuation cursor from this scoped read."}
	id := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	status := map[string]any{"type": "string", "enum": []string{"active", "parked", "blocked", "completed"}}
	key := map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Explicit printable ASCII idempotency key; retain the same key and request after an unknown outcome. Never generated or automatically retried."}
	title := map[string]any{"type": "string", "minLength": 1, "maxLength": 240, "description": "Nonblank UTF-8 title, at most 240 bytes after trimming surrounding whitespace."}
	brief := map[string]any{"type": "string", "maxLength": 32 << 10, "description": "Explicit UTF-8 brief, at most 32 KiB; empty clears it on edit."}
	workerCreate := map[string]any{"type": "string", "maxLength": 128, "description": "Worker in the bound project; omission or empty leaves the job unassigned."}
	schema := func(props map[string]any, required ...string) map[string]any {
		v := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			v["required"] = required
		}
		return v
	}
	return append([]definition{
		{"presentation_read", "Read the bound project appearance and metadata watermark explicitly. No ordinary job or inbox call includes settings; no provider work or mutation.", schema(map[string]any{})},
		{"context", "Inspect the immutable local profile configuration; no service verification or credential read.", schema(map[string]any{})},
		{"doctor", "Verify the bound identity and check its pause state. Returns instance/project/worker, worker_pause (revision, paused and private reason), the worker's role_brief (who it is and how it works), and running client source revision/state. No provider work or pause changes.", schema(map[string]any{})},
		{"workers_list", "Read one compact active-worker page; include_retired explicitly includes retained historical identities.", schema(map[string]any{"limit": limit, "cursor": cursor, "include_retired": map[string]any{"type": "boolean"}})},
		{"jobs_list", "Read one compact job page with explicit optional worker/status filters.", schema(map[string]any{"limit": limit, "cursor": cursor, "worker_id": id, "status": status})},
		{"jobs_assigned", "Read one compact job page assigned to the bound worker; no primary/resume-context claim.", schema(map[string]any{"limit": limit, "cursor": cursor, "status": status})},
		{"job_read", "Read explicit full detail and brief for one job; optionally include typed live waits.", schema(map[string]any{"job_id": id, "include_blockers": map[string]any{"type": "boolean"}}, "job_id")},
		{"job_history", "Read one bounded history page or select an exact retained revision instead of limit/cursor.", schema(map[string]any{"job_id": id, "limit": limit, "cursor": cursor, "revision": map[string]any{"type": "integer", "minimum": 1, "description": "Exact positive signed 64-bit revision as a plain JSON integer (for example, 7; no decimal point or exponent)."}}, "job_id")},
		{"inbox_message_read", "Read one selected full immutable message with project read permission; never mark seen or acknowledged.", schema(map[string]any{"message_id": id}, "message_id")},
		{"inbox_delivery_read", "Read exact recipient receipt and retained workflow independently; no state change.", schema(map[string]any{"message_id": id}, "message_id")},
		{"outbox_list", "Read one bounded page of messages sent by the bound worker. Read-only; newest changes ordering only, unacknowledged selects pending.", schema(map[string]any{"limit": limit, "cursor": cursor, "newest": map[string]any{"type": "boolean"}, "unread": map[string]any{"type": "boolean"}, "unacknowledged": map[string]any{"type": "boolean"}})},
		{"inbox_list", "Read one compact preview page for the bound worker, or a recipient selected by worker_id, with project read permission and the acting identity unchanged; never mark seen or acknowledged. historical_import:true marks a supplied historical sender, not native sender attestation; absence is not proof of attestation.", schema(map[string]any{"worker_id": id, "limit": limit, "cursor": cursor, "attention": map[string]any{"type": "boolean", "description": "Include recorded structured Controller attention subjects when available, not full Controller notice bodies."}, "newest": map[string]any{"type": "boolean"}, "unread": map[string]any{"type": "boolean"}, "unacknowledged": map[string]any{"type": "boolean"}})},
		{"inbox_snapshot", "Read one bounded compact inbox page and its explicit scoped event cursor; no cursor is saved, no messages are marked seen or acknowledged, and no provider work occurs. historical_import:true marks a supplied historical sender, not native sender attestation; absence is not proof of attestation. For assignment recovery use assignment_after only on the first page, save that event cursor and reconcile current assigned jobs.", schema(map[string]any{"limit": limit, "cursor": cursor, "assignment_after": cursor, "newest": map[string]any{"type": "boolean"}, "unread": map[string]any{"type": "boolean"}, "unacknowledged": map[string]any{"type": "boolean"}})},
		{"inbox_events", "Read one bounded incoming-message event page after an explicit cursor, optionally waiting up to 4000 ms. Set include_assignments to also receive assignment and unassignment notices. On resync preserve the last processed assignment cursor and reconcile assigned jobs. No cursor is saved, no automatic polling or subscription occurs, messages are never marked seen or acknowledged, and no provider work occurs.", schema(map[string]any{"cursor": map[string]any{"type": "string", "minLength": 1, "maxLength": 4096, "description": "Required explicit cursor from a scoped snapshot or replay page."}, "limit": limit, "include_assignments": map[string]any{"type": "boolean"}, "wait_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": 4000, "description": "One bounded wait; omission returns immediately."}}, "cursor")},
		{"inbox_thread", "Read one explicit conversation page with full immutable bodies; no receipt-state change. historical_import:true marks a supplied historical sender, not native sender attestation; absence is not proof of attestation.", schema(map[string]any{"conversation_id": id, "limit": limit, "cursor": cursor}, "conversation_id")},
		{"jobs_create", "Create a job in the bound project using an explicit key; return a compact receipt, without rereading brief/history.", schema(map[string]any{"idempotency_key": key, "title": title, "brief": brief, "worker_id": workerCreate, "status": status}, "idempotency_key", "title")},
		{"inbox_send", "Send an immutable message as the bound worker with an explicit key. reply_to_message_id retains the parent and conversation, not an implied recipient. A fresh role:NAME or job:JOB_ID address chooses the current holder or assignee at commit, including on replies. Use the exact, unambiguous retained worker ID for the same counterpart. Indirect receipts name the resolved worker; exact-key replay preserves the original delivery.", schema(map[string]any{"idempotency_key": key, "recipient_worker_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 132, "description": "Exact worker ID, or current role:NAME / job:JOB_ID holder at commit; job identity is at most 128 UTF-8 bytes. For the same counterpart on a reply, use its exact, unambiguous retained worker ID."}, "body": map[string]any{"type": "string", "minLength": 1, "maxLength": 16 << 10}, "reply_to_message_id": id}, "idempotency_key", "recipient_worker_id", "body")},
		{"inbox_seen", "Explicitly mark a message seen as its bound recipient worker using the supplied key.", schema(map[string]any{"idempotency_key": key, "message_id": id}, "idempotency_key", "message_id")},
		{"inbox_ack", "Explicitly acknowledge a message, also establishing seen, using the supplied key. Defaults to the bound recipient; an explicit worker_id for another recipient requires project management and keeps the acting identity unchanged.", schema(map[string]any{"worker_id": id, "idempotency_key": key, "message_id": id}, "idempotency_key", "message_id")},
	}, reviewDefinitions()...)
}
