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
	return definition{"actions_job_log_read", "Read one GitHub Actions job log of the bound project repository without downloading it yourself. Without offset or scan_from: windows around recognized failure lines (for example, ##[error], FAILURE:, * What went wrong:, or an error: prefix followed by a space) — the earliest two and latest four — plus the last 40 lines, with byte offsets. The response byte cap may omit every failure window; page from the reported failure offsets for detail. The reader tries the end first. If the end read's own deadline expires without a result while the overall request is still active, it tries scanning from byte zero. The fallback may return a partial prefix whose tail need not reach the log end. A body error after usable end-read progress can return partial output with a resume offset. Other end-read errors without a result, or a fallback that fails or yields no complete lines without proving the log is empty, return the original end-read error. A confirmed empty log returns successfully. When resume_offset is present, pass it as scan_from to continue scanning, or as offset to page from there. No matches in a partial scan does not rule out other failures. With scan_from: begin at the first whole line at or after that byte, without the end-first read or fallback. With offset: up to 32 KiB of whole lines. Follow next_offset even when the page is empty and the cursor is still inside an oversized line. Lines over 400 bytes are truncated with an ellipsis; paging cannot recover omitted text. The log is streamed, never stored; one read at a time per instance, shared with the other Actions diagnostics. Read-only: no rerun, cancellation or CI verdict. Find job IDs with actions_run_read.", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"job_id"}, "not": map[string]any{"required": []string{"offset", "scan_from"}}, "properties": map[string]any{"job_id": map[string]any{"type": "integer", "minimum": 1}, "offset": map[string]any{"type": "integer", "minimum": 0}, "scan_from": map[string]any{"type": "integer", "minimum": 0}}}}
}
