package mcpadapter

import (
	"encoding/json"
	"fmt"
	"math"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func jobProgressTool(name string) bool {
	switch name {
	case "job_update", "job_log_read", "job_progress_history", "job_checklist_read", "job_checklist_replace", "job_checklist_item_update", "job_checklist_history":
		return true
	}
	return false
}

func jobProgressArguments(name string, data json.RawMessage) (arguments, error) {
	var args arguments
	switch name {
	case "job_update":
		var fields map[string]json.RawMessage
		if strictjson.Validate(data) != nil || json.Unmarshal(data, &fields) != nil || fields == nil {
			return args, jobUpdateDiagnostic("job_update", "Use one JSON object with unique declared keys and valid Unicode.")
		}
		if json.Unmarshal(fields["job_id"], &args.id) != nil || !validID(args.id) {
			return args, jobUpdateDiagnostic("job_id", "Use the complete job ID returned by the service.")
		}
		if json.Unmarshal(fields["idempotency_key"], &args.key) != nil || !validKey(args.key) {
			return args, jobUpdateDiagnostic("idempotency_key", "Use an explicit printable ASCII key of 1–128 bytes without surrounding whitespace.")
		}
		delete(fields, "job_id")
		delete(fields, "idempotency_key")
		body, _ := json.Marshal(fields)
		patch, err := client.DecodeJobPatch(body)
		if err != nil {
			return args, invalidJobUpdatePatch(fields)
		}
		args.patch = patch
	case "job_checklist_replace":
		var in struct {
			ID                string          `json:"job_id"`
			Key               string          `json:"idempotency_key"`
			JobRevision       *int64          `json:"expected_job_revision"`
			ChecklistRevision *int64          `json:"expected_revision"`
			Items             json.RawMessage `json:"items"`
		}
		if strictjson.Decode(data, &in) != nil || !validID(in.ID) || !validKey(in.Key) || in.JobRevision == nil || in.ChecklistRevision == nil {
			return args, invalidArguments()
		}
		items, err := client.DecodeJobChecklistItems(in.Items)
		if err != nil {
			return args, invalidArguments()
		}
		args.checklist = client.ReplaceChecklistRequest{ExpectedJobRevision: *in.JobRevision, ExpectedRevision: *in.ChecklistRevision, Items: items}
		if client.ValidateJobChecklistRequest(args.checklist) != nil {
			return args, invalidArguments()
		}
		args.id, args.key = in.ID, in.Key
	case "job_checklist_item_update":
		var in struct {
			ID       string `json:"job_id"`
			ItemID   string `json:"item_id"`
			Key      string `json:"idempotency_key"`
			Revision *int64 `json:"expected_revision"`
			Done     *bool  `json:"done"`
		}
		if strictjson.Decode(data, &in) != nil || !validID(in.ID) || !client.ValidChecklistItemID(in.ItemID) || !validKey(in.Key) || in.Revision == nil || in.Done == nil {
			return args, invalidArguments()
		}
		args.checklistItem = client.UpdateChecklistItemRequest{ExpectedRevision: *in.Revision, Done: *in.Done}
		if client.ValidateChecklistItemRequest(args.checklistItem) != nil {
			return args, invalidArguments()
		}
		args.id, args.itemID, args.key = in.ID, in.ItemID, in.Key
	case "job_checklist_read":
		var in jobInput
		if strictjson.Decode(data, &in) != nil || !validID(in.JobID) {
			return args, invalidArguments()
		}
		args.id = in.JobID
	default:
		var in struct {
			JobID  string  `json:"job_id"`
			Limit  *int    `json:"limit,omitempty"`
			Cursor *string `json:"cursor,omitempty"`
		}
		if strictjson.Decode(data, &in) != nil || !validID(in.JobID) {
			return args, invalidArguments()
		}
		args.id, args.limit = in.JobID, 20
		if in.Limit != nil {
			if *in.Limit < 1 || *in.Limit > 100 {
				return args, invalidArguments()
			}
			args.limit = *in.Limit
		}
		if in.Cursor != nil {
			if !validEventCursor(*in.Cursor) {
				return args, invalidArguments()
			}
			args.cursor = *in.Cursor
		}
	}
	return args, nil
}

func jobProgressDefinitions() []definition {
	schema := func(properties map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	id := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	key := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	revision := map[string]any{"type": "integer", "minimum": 1, "maximum": int64(math.MaxInt64)}
	limit := map[string]any{"type": "integer", "minimum": 1, "maximum": 100}
	cursor := map[string]any{"type": "string", "minLength": 1, "maxLength": 4096}
	text := func(max int) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "maxLength": max}
	}
	item := schema(map[string]any{"id": map[string]any{"type": "string", "pattern": "^[A-Za-z0-9_-]{1,128}$"}, "text": text(1024), "done": map[string]any{"type": "boolean"}}, "id", "text", "done")
	return []definition{
		{"job_update", "Edit selected job fields atomically. Supply job_id, expected_revision, idempotency_key, and at least one edit. Progress has summary, next and evidence. For parked jobs name the wait, or use kind idea to leave it quiet. Add one typed blocker with add_blocker or clear one exact ID with clear_blocker. When a long command on your machine is all that is left to wait for, add a command blocker (command_id, wait_seconds, and text saying what it is) and end your turn: you are woken when it ends. Use quiet_timeout_seconds=0 to reset the job's threshold. A job closes in one call, in one of two ways. Done, once the work is live: status completed, result, and what_changed with a size (big, small, or none when there is nothing to see; title at most 240 UTF-8 bytes, body at most 2,000 UTF-8 bytes). Not going to be done: dropped with a reason, and nothing else. If the job needs_check, send result and what_changed without the status, and ask a chat that didn't build it to record check in a later edit. Omit unchanged fields. Returns a receipt without automatic retry.", jobUpdateSchema()},
		{"job_log_read", "Read what happened on a job, newest first: updates, questions and answers, changes to its state, assignee, waits and done_when, the result and any check, and when its agent went quiet. One page of exact history; job_read has the current state.", schema(map[string]any{"job_id": id, "limit": limit, "cursor": cursor}, "job_id")},
		{"job_progress_history", "Read one explicit current-progress archive page, newest first; no automatic continuation or source-archive fanout.", schema(map[string]any{"job_id": id, "limit": limit, "cursor": cursor}, "job_id")},
		{"job_checklist_read", "Read the current ordered checklist and current job revision; an empty initial checklist has revision zero.", schema(map[string]any{"job_id": id}, "job_id")},
		{"job_checklist_replace", "Replace the ordered checklist using explicit job/checklist revision guards and key; stable item IDs preserve identity across completion, reopen and reorder. Does not edit the brief.", schema(map[string]any{"job_id": id, "idempotency_key": key, "expected_job_revision": revision, "expected_revision": map[string]any{"type": "integer", "minimum": 0, "maximum": int64(math.MaxInt64 - 1)}, "items": map[string]any{"type": "array", "maxItems": 100, "items": item}}, "job_id", "idempotency_key", "expected_job_revision", "expected_revision", "items")},
		{"job_checklist_item_update", "Complete or reopen one existing checklist item using only the checklist revision and explicit key. Preserves all text, IDs and order; unrelated job progress edits do not invalidate this guard.", schema(map[string]any{"job_id": id, "item_id": map[string]any{"type": "string", "pattern": "^[A-Za-z0-9_-]{1,128}$"}, "idempotency_key": key, "expected_revision": map[string]any{"type": "integer", "minimum": 1, "maximum": int64(math.MaxInt64 - 1)}, "done": map[string]any{"type": "boolean"}}, "job_id", "item_id", "idempotency_key", "expected_revision", "done")},
		{"job_checklist_history", "Read one explicit checklist revision archive page, newest first; full prior ordered states remain available after removals.", schema(map[string]any{"job_id": id, "limit": limit, "cursor": cursor}, "job_id")},
	}
}

func jobUpdateSchema() map[string]any {
	text := func(n int) map[string]any {
		return map[string]any{"type": "string", "maxLength": n, "description": fmt.Sprintf("At most %d UTF-8 bytes. Omit to preserve; an empty string clears this field.", n)}
	}
	progress := map[string]any{"type": "object", "additionalProperties": false, "minProperties": 1, "properties": map[string]any{"summary": text(8 << 10), "next": text(8 << 10), "evidence": map[string]any{"type": "array", "maxItems": 10, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 1024}}}}
	schema := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"job_id", "idempotency_key", "expected_revision"}, "properties": map[string]any{"job_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 128}, "idempotency_key": map[string]any{"type": "string", "minLength": 1, "maxLength": 128}, "expected_revision": map[string]any{"type": "integer", "minimum": 1, "maximum": int64(math.MaxInt64 - 1)}, "title": map[string]any{"type": "string", "minLength": 1, "maxLength": 240}, "brief": text(32 << 10), "worker_id": text(128), "status": map[string]any{"type": "string", "enum": []string{"active", "parked", "blocked", "completed"}}, "progress": progress}}
	properties := schema["properties"].(map[string]any)
	properties["add_blocker"] = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"kind"},
		"properties": map[string]any{
			"kind":           map[string]any{"type": "string", "enum": []string{"job", "pr_merged", "ci", "command", "person", "text", "date", "codex_usage", "idea", "job_changed"}},
			"job_id":         map[string]any{"type": "string", "maxLength": 128, "description": "For job (including a release job) or job_changed."},
			"since_revision": map[string]any{"type": "integer", "minimum": 1, "description": "For job_changed only. Give the last revision you read of job_id to wake on its next update, including completion."},
			"pull_number":    map[string]any{"type": "integer", "minimum": 1, "maximum": 2147483647, "description": "For pr_merged and ci, and nothing else with it."},
			"worker_id":      map[string]any{"type": "string", "maxLength": 128, "description": "For person or codex_usage."},
			"until":          map[string]any{"type": "string", "description": "For date only. UTC to the second, e.g. 2027-01-31T12:00:00Z."},
			"text":           map[string]any{"type": "string", "maxLength": jobblocker.MaxTextBytes, "description": fmt.Sprintf("For person, text and command, at most %d UTF-8 bytes. The other kinds refuse it: explain those in progress.", jobblocker.MaxTextBytes)},
			"command_id":     map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "For command: the ID your machine's command runner printed for a command that runs apart from this chat."},
			"wait_seconds":   map[string]any{"type": "integer", "minimum": jobblocker.MinWaitSeconds, "maximum": jobblocker.MaxWaitSeconds, "description": "For command: the longest wait. You are woken then even if nothing is known about the command."},
		}}
	properties["clear_blocker"] = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"id"},
		"properties": map[string]any{"id": text(128), "reason": text(jobblocker.MaxTextBytes)}}
	properties["quiet_timeout_seconds"] = map[string]any{"type": "integer", "minimum": 0, "maximum": jobblocker.MaxQuietSeconds}
	properties["what_changed"] = map[string]any{"type": "object", "additionalProperties": false,
		"description": "What this job changed for the people who use the project, written once it is live and needed to finish a job. In plain words: no IDs, commits or review progress. It appears on the What changed page and is stored as the job's shareable summary. A new title adds an entry, the same title corrects it, and the same title with only a size moves it. To say there is nothing to see, or to withdraw the job's entries, send size none alone.",
		"properties": map[string]any{
			"title":             map[string]any{"type": "string", "maxLength": 240, "description": "At most 240 UTF-8 bytes (fewer characters when they use multiple bytes)."},
			"body":              map[string]any{"type": "string", "maxLength": 2000, "description": "At most 2,000 UTF-8 bytes (fewer characters when they use multiple bytes)."},
			"size":              map[string]any{"type": "string", "enum": []string{"big", "small", "none"}, "description": "big: people will use it or notice it; shown in full with its body. small: a one-line title under Smaller changes, no body needed. none: nothing to see, such as internal work. When in doubt between two, take the smaller."},
			"expected_revision": map[string]any{"type": "integer", "minimum": 0, "maximum": int64(math.MaxInt64 - 1), "description": "Optional: the job read's summary_revision. When given, a summary changed since then is refused with summary_revision_conflict."},
		}}
	properties["done_when"] = doneWhenSchema()
	properties["needs_check"] = needsCheckSchema()
	properties["approved_work"] = approvedWorkSchema()
	properties["asked_by"] = askedBySchema()
	properties["show_visitors"] = showVisitorsSchema()
	properties["check_off_reason"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 2000, "description": "With needs_check false: why this job no longer needs its check, such as being obsolete. It stays in the job's history."}
	properties["result"] = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"delivered"},
		"description": "What was delivered and how you checked it, once, at the end. For a feature or setting, say where you saw it switched on and working in use. Keep the job open until then. For a small fix, leave how_checked out if nobody checked.",
		"properties":  map[string]any{"delivered": map[string]any{"type": "string", "minLength": 1, "maxLength": 4 << 10}, "how_checked": map[string]any{"type": "string", "maxLength": 2000, "description": "Where did you see the feature or setting switched on and working in use?"}}}
	properties["dropped"] = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"reason"},
		"description": "Close a job that won't be done. It needs no result, check or what_changed, and never shows on What changed. Work that did ship is done, not dropped.",
		"properties": map[string]any{
			"reason":      map[string]any{"type": "string", "enum": []string{"redundant", "replaced", "not_worth_it", "not_needed", "other"}, "description": "replaced needs replaced_by. other needs note."},
			"replaced_by": map[string]any{"type": "string", "maxLength": 128, "description": "With replaced: the ID of the job that takes over."},
			"note":        map[string]any{"type": "string", "maxLength": 1000, "description": "Why, in a line. Optional except with other."},
		}}
	properties["check"] = map[string]any{"type": "object", "additionalProperties": false, "required": []string{"matches", "note"},
		"description": "Only on a job that needs_check, in a separate edit after the result, and never by the chat that built it: whether the result matches done_when. In note, say which chat checked and what you compared. When both chats use one worker, the job shows that. true finishes the job; false sends the note to its assignee. Look at the real thing, and at earlier versions of done_when.",
		"properties":  map[string]any{"matches": map[string]any{"type": "boolean"}, "note": map[string]any{"type": "string", "minLength": 1, "maxLength": 2000}}}
	// Keep the root a plain typed object. Some hosts flatten an anyOf of
	// required-field alternatives into permissive object unions, hiding every
	// useful field. Runtime admission still requires at least one actual edit.
	schema["minProperties"] = 4
	return schema
}

func doneWhenSchema() map[string]any {
	return map[string]any{"type": "string", "maxLength": 2000, "description": "What finished looks like, in use and not just merged, including any limits. Written once at the start; every change stays visible on the job."}
}

func approvedWorkSchema() map[string]any {
	return map[string]any{"type": "string", "maxLength": 1000, "description": "What the user has said yes to on this job and isn't finished, in a line. While it is set, FireController alerts when nobody is working on the job, even if it is parked. Shorten it as parts finish and empty it when they are done. If the user says not now, that takes the approval back: empty it when you park the job, and write the reason in progress. A job can't finish while it is set."}
}

func askedBySchema() map[string]any {
	return map[string]any{"type": "string", "maxLength": 128, "description": "The person who asked for this job, when one did: a name from people_list. Questions on the job go to them. Empty means nobody in particular."}
}

func showVisitorsSchema() map[string]any {
	return map[string]any{"type": "boolean", "description": client.ShowVisitorsHint}
}

func needsCheckSchema() map[string]any {
	return map[string]any{"type": "boolean", "description": "A chat that didn't build it must confirm the result matches done_when before the job can finish. For features, not small fixes. Switching it off needs check_off_reason."}
}
