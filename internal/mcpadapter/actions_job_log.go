package mcpadapter

import (
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func actionsJobLogArguments(raw json.RawMessage) (arguments, error) {
	var args arguments
	_, err := actionsIntegerArguments(raw, &args.actionsJobLog)
	if err != nil {
		return args, err
	}
	if client.ValidateActionsJobLogOptions(args.actionsJobLog) != nil {
		return args, invalidArguments()
	}
	return args, nil
}
func actionsJobLogDefinition() definition {
	return definition{"actions_job_log_read", "Read one GitHub Actions job log of the bound project repository without downloading it yourself. Without offset: windows around failure lines (##[error], FAILURE:, What went wrong, FAILED, error:) — at most the earliest two and latest four in the scanned portion — plus the last 40 available lines, with byte offsets. The scanner lists up to 50 offsets of other omitted windows; the list can be incomplete. The 96 KiB encoded response may trim earliest retained windows and add their offsets. The end of the log is read first; when a log is too big or slow to scan in time, the answer contains the retained failure windows from the bounded scan and, when the scan can go on, resume_offset, the first unscanned byte: pass it as scan_from to scan the rest for failures, or as offset to page it. A truncated answer without resume_offset is incomplete and cannot be continued. With offset: up to 32 KiB of whole lines from that byte offset and next_offset to continue. Whole lines can have their displayed text clipped to 400 bytes. If a line does not fit the bounded page read, actions_job_log_line_exceeds_page_window means there is no next offset. Stop paging on that result or a non-advancing next_offset; do not guess an offset. The log is streamed, never stored; one read at a time per instance, shared with the other Actions diagnostics. Read-only: no rerun, cancellation or CI verdict. Find job IDs with actions_run_read.", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"job_id"}, "not": map[string]any{"required": []string{"offset", "scan_from"}}, "properties": map[string]any{"job_id": map[string]any{"type": "integer", "minimum": 1}, "offset": map[string]any{"type": "integer", "minimum": 0}, "scan_from": map[string]any{"type": "integer", "minimum": 0}}}}
}
