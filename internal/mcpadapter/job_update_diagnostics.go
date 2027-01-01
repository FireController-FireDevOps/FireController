package mcpadapter

import (
	"encoding/json"
	"math"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func jobUpdateDiagnostic(field, requirement string) *Diagnostic {
	return diagnostic("invalid_arguments", field+": "+requirement, "Correct the job_update arguments. No request was sent; no profile, credential or job state was changed.")
}

// blockerRequirement says exactly which fields one kind of blocker takes.
func blockerRequirement(kind string) string {
	const elsewhere = " Put any explanation in progress."
	switch kind {
	case jobblocker.Changed:
		return "Kind job_changed takes job_id and since_revision."
	case jobblocker.Job:
		return "Kind job takes only job_id, without text." + elsewhere
	case jobblocker.CI, jobblocker.PRMerged:
		return "Kind " + kind + " takes only pull_number, without text." + elsewhere
	case jobblocker.Person:
		return "Kind person takes worker_id and text."
	case jobblocker.Date:
		return "Kind date takes only until, in UTC to the second, e.g. 2027-01-31T12:00:00Z."
	case jobblocker.Codex:
		return "Kind codex_usage takes only worker_id."
	case jobblocker.Idea:
		return "Kind idea takes no other fields."
	case jobblocker.Text:
		return "Kind text takes only text."
	case jobblocker.Command:
		return "Kind command takes command_id, wait_seconds from 60 to 86400, and text."
	}
	return "Use kind job, job_changed, pr_merged, ci, command, person, text, date, codex_usage or idea, with only the fields that kind takes."
}

// Diagnose a refused patch, never echoing authored text or undeclared keys.
// DecodeJobPatch remains the sole admission/normalization owner; valid calls
// take no extra diagnostic pass and retain their existing request semantics.
func invalidJobUpdatePatch(fields map[string]json.RawMessage) *Diagnostic {
	var revision int64
	if json.Unmarshal(fields["expected_revision"], &revision) != nil || revision < 1 || revision == math.MaxInt64 {
		return jobUpdateDiagnostic("expected_revision", "Use the job's current integer revision, at least 1 and below 9223372036854775807.")
	}
	for name := range fields {
		switch name {
		case "expected_revision", "title", "brief", "worker_id", "status", "progress", "add_blocker", "clear_blocker", "quiet_timeout_seconds", "what_changed", "done_when", "needs_check", "result", "check", "approved_work", "check_off_reason", "asked_by", "show_visitors", "dropped":
		case "blocked_by":
			return jobUpdateDiagnostic("blocked_by", "Manage typed waits with add_blocker or clear_blocker.")
		case "summary", "next", "evidence":
			return jobUpdateDiagnostic("progress."+name, "Put this member inside the progress object, not at the top level.")
		default:
			return jobUpdateDiagnostic("job_update", "Use declared job fields. Manage typed waits with add_blocker or clear_blocker.")
		}
	}
	for _, rule := range []struct {
		name     string
		max      int
		nonblank bool
	}{{"title", 240, true}, {"brief", 32 << 10, false}, {"worker_id", 128, false}, {"status", 16, true}} {
		raw, present := fields[rule.name]
		if !present {
			continue
		}
		var value string
		if string(raw) == "null" || json.Unmarshal(raw, &value) != nil {
			return jobUpdateDiagnostic(rule.name, "Use a string; omit unchanged fields rather than supplying null.")
		}
		measured := value
		if rule.name == "title" || rule.name == "worker_id" {
			measured = strings.TrimSpace(value)
		}
		if len(measured) > rule.max || rule.nonblank && strings.TrimSpace(value) == "" {
			switch rule.name {
			case "title":
				return jobUpdateDiagnostic("title", "Use nonblank text of at most 240 UTF-8 bytes.")
			case "brief":
				return jobUpdateDiagnostic("brief", "Use at most 32768 UTF-8 bytes; an empty string clears the brief.")
			case "worker_id":
				return jobUpdateDiagnostic("worker_id", "Use a complete worker ID of at most 128 bytes, or an empty string to unassign.")
			default:
				return jobUpdateDiagnostic("status", "Use active, parked, blocked or completed.")
			}
		}
		if rule.name == "worker_id" && measured != "" && !validID(measured) {
			return jobUpdateDiagnostic("worker_id", "Use the complete worker ID returned by the service, or an empty string to unassign.")
		}
		if rule.name == "status" && value != "active" && value != "parked" && value != "blocked" && value != "completed" {
			return jobUpdateDiagnostic("status", "Use active, parked, blocked or completed.")
		}
	}
	if fields["add_blocker"] != nil || fields["clear_blocker"] != nil {
		var status string
		if json.Unmarshal(fields["status"], &status) == nil && status == "completed" {
			return jobUpdateDiagnostic("status", "Completed status cannot be combined with an add_blocker or clear_blocker edit.")
		}
	}
	if raw, present := fields["add_blocker"]; present {
		if fields["clear_blocker"] != nil {
			return jobUpdateDiagnostic("add_blocker", "Add or clear one blocker per edit, not both.")
		}
		var blocker jobblocker.Input
		if strictjson.Decode(raw, &blocker) != nil || !blocker.Valid() {
			return jobUpdateDiagnostic("add_blocker", blockerRequirement(blocker.Kind))
		}
	}
	if raw, present := fields["clear_blocker"]; present {
		var clear jobblocker.Clear
		if strictjson.Decode(raw, &clear) != nil || !clear.Valid() {
			return jobUpdateDiagnostic("clear_blocker", "Use the blocker's exact id from the job and an optional reason of at most 4096 bytes.")
		}
	}
	if raw, present := fields["what_changed"]; present {
		var summary map[string]json.RawMessage
		if json.Unmarshal(raw, &summary) == nil {
			if value, present := summary["expected_revision"]; present {
				var revision *int64
				if json.Unmarshal(value, &revision) != nil || revision == nil || *revision < 0 || *revision == math.MaxInt64 {
					return jobUpdateDiagnostic("what_changed.expected_revision", "Use an integer at least 0 and below 9223372036854775807, or omit this member.")
				}
			}
		}
		var note client.WhatChanged
		if strictjson.Decode(raw, &note) != nil || client.ValidateJobPatch(client.UpdateJobRequest{ExpectedRevision: 1, WhatChanged: &note}) != nil {
			return jobUpdateDiagnostic("what_changed", "Use a nonblank title of at most 240 bytes, a body of at most 2000 and size big, or size small with just a title. Use size none alone when there is nothing to see. An empty title and body withdraw the entries.")
		}
	}
	if raw, present := fields["check_off_reason"]; present {
		body, _ := json.Marshal(map[string]json.RawMessage{"expected_revision": json.RawMessage("1"), "needs_check": fields["needs_check"], "check_off_reason": raw})
		if _, err := client.DecodeJobPatch(body); err != nil {
			return jobUpdateDiagnostic("check_off_reason", "Use it with needs_check false: why, in at most 2000 UTF-8 bytes.")
		}
	}
	if raw, present := fields["dropped"]; present {
		body, _ := json.Marshal(map[string]json.RawMessage{"expected_revision": json.RawMessage("1"), "dropped": raw})
		if _, err := client.DecodeJobPatch(body); err != nil {
			return jobUpdateDiagnostic("dropped", "Use a reason: redundant, replaced (with replaced_by, a job ID), not_worth_it, not_needed or other (with a note). A note is at most 1000 bytes.")
		}
		for _, name := range []string{"result", "check", "what_changed", "status"} {
			if fields[name] == nil {
				continue
			}
			body, _ := json.Marshal(map[string]json.RawMessage{"expected_revision": json.RawMessage("1"), "dropped": raw, name: fields[name]})
			if _, err := client.DecodeJobPatch(body); err != nil {
				return jobUpdateDiagnostic("dropped", "A dropped job has no result, check, status or what_changed entry. Send dropped without them, or finish the job as done.")
			}
		}
	}
	if fields["result"] != nil && fields["check"] != nil {
		return jobUpdateDiagnostic("check", "Record the result first, then the check in a separate edit by a chat that didn't build it.")
	}
	for name, requirement := range map[string]string{
		"done_when":     "Use plain text of at most 2000 UTF-8 bytes.",
		"needs_check":   "Use true or false.",
		"show_visitors": "Use true or false.",
		"asked_by":      "Use one person's name from people_list, at most 128 bytes, or an empty string.",
		"approved_work": "Use plain text of at most 1000 UTF-8 bytes.",
		"result":        "Use an object with delivered (at most 4096 bytes) and optional how_checked (at most 2000).",
		"check":         "Use an object with matches (true or false) and a note of at most 2000 bytes.",
	} {
		if raw, present := fields[name]; present {
			body, _ := json.Marshal(map[string]json.RawMessage{"expected_revision": json.RawMessage("1"), name: raw})
			if _, err := client.DecodeJobPatch(body); err != nil {
				return jobUpdateDiagnostic(name, requirement)
			}
		}
	}
	if raw, present := fields["progress"]; present {
		var progress map[string]json.RawMessage
		if json.Unmarshal(raw, &progress) != nil || len(progress) == 0 {
			return jobUpdateDiagnostic("progress", "Use a nonempty object containing only the changed summary, next or evidence members.")
		}
		total := 0
		for name := range progress {
			if name != "summary" && name != "next" && name != "evidence" {
				return jobUpdateDiagnostic("progress", "Only summary, next and evidence are supported; omit unchanged members.")
			}
		}
		for _, rule := range []struct {
			name string
			max  int
		}{{"summary", 8 << 10}, {"next", 8 << 10}} {
			value, present := progress[rule.name]
			if !present {
				continue
			}
			var text string
			if string(value) == "null" || json.Unmarshal(value, &text) != nil {
				return jobUpdateDiagnostic("progress."+rule.name, "Use a string; an empty string clears this member.")
			}
			if len(text) > rule.max {
				return jobUpdateDiagnostic("progress."+rule.name, "Use at most 8192 UTF-8 bytes.")
			}
			for _, r := range text {
				if r == 127 || r < 32 && r != '\t' && r != '\n' && r != '\r' {
					return jobUpdateDiagnostic("progress."+rule.name, "Use text without control characters other than tab, carriage return and newline.")
				}
			}
			total += len(text)
		}
		if value, present := progress["evidence"]; present {
			var refs []string
			if json.Unmarshal(value, &refs) != nil || refs == nil || len(refs) > 10 {
				return jobUpdateDiagnostic("progress.evidence", "Use an array of at most 10 nonblank string references; [] clears it.")
			}
			for _, ref := range refs {
				if strings.TrimSpace(ref) == "" || len(ref) > 1024 {
					return jobUpdateDiagnostic("progress.evidence", "Each reference must be nonblank and at most 1024 UTF-8 bytes.")
				}
				for _, r := range ref {
					if r == 127 || r < 32 && r != '\t' && r != '\n' && r != '\r' {
						return jobUpdateDiagnostic("progress.evidence", "Use references without control characters other than tab, carriage return and newline.")
					}
				}
				total += len(ref)
			}
		}
		if total > 16<<10 {
			return jobUpdateDiagnostic("progress", "The supplied progress text and evidence together must fit within 16384 UTF-8 bytes.")
		}
	}
	if len(fields) > 1 {
		return jobUpdateDiagnostic("job_update", "Review the supplied edit fields; one or more values or combinations are invalid. Text limits count UTF-8 bytes.")
	}
	return jobUpdateDiagnostic("job_update", "Supply at least one valid edit, such as title, brief, status, progress or add_blocker. Text limits count UTF-8 bytes.")
}
