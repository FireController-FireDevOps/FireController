package mcpadapter

import (
	"bytes"
	"encoding/json"

	"github.com/benhook1013/FireController/internal/client"
	"github.com/benhook1013/FireController/internal/strictjson"
)

func actionsJobLogArguments(raw json.RawMessage) (arguments, error) {
	var args arguments
	if len(raw) == 0 || len(raw) > 4096 || strictjson.Decode(raw, &args.actionsJobLog) != nil {
		return args, invalidArguments()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return args, invalidArguments()
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return args, invalidArguments()
		}
	}
	if client.ValidateActionsJobLogOptions(args.actionsJobLog) != nil {
		return args, invalidArguments()
	}
	return args, nil
}
func actionsJobLogDefinition() definition {
	return definition{"actions_job_log_read", "Read one GitHub Actions job log of the bound project repository without downloading it yourself. Without offset: windows around failure lines (##[error], FAILURE:, What went wrong, FAILED, error:) — the earliest two and latest four — plus the last 40 lines, with byte offsets; offsets of other failure windows are listed. The reader tries the end first. If the end read's own deadline expires without a result while the overall request is still active, it tries scanning from byte zero. The fallback may return a partial prefix whose tail need not reach the log end. Other end-read errors, or a fallback that fails or yields no complete lines, return the original end-read error without a log result. When resume_offset is present, pass it as scan_from to continue scanning, or as offset to page from there. No matches in a partial scan does not rule out other failures. With offset: a line-aligned page of up to 32 KiB, with next_offset to continue. Lines over 400 bytes are truncated with an ellipsis; paging advances past the full line and cannot recover omitted text. The log is streamed, never stored; one read at a time per instance, shared with the other Actions diagnostics. Read-only: no rerun, cancellation or CI verdict. Find job IDs with actions_run_read.", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"job_id"}, "properties": map[string]any{"job_id": map[string]any{"type": "integer", "minimum": 1}, "offset": map[string]any{"type": "integer", "minimum": 0}, "scan_from": map[string]any{"type": "integer", "minimum": 0}}}}
}
