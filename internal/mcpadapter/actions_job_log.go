package mcpadapter

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func actionsJobLogArguments(raw json.RawMessage) (arguments, error) {
	var args arguments
	var fields map[string]json.RawMessage
	if len(raw) == 0 || len(raw) > 4096 || strictjson.Validate(raw) != nil ||
		json.Unmarshal(raw, &fields) != nil || fields == nil || len(fields) > 3 {
		return args, invalidArguments()
	}
	for key, raw := range fields {
		value, ok := exactActionsJobLogInteger(strings.TrimSpace(string(raw)))
		if !ok {
			return args, invalidArguments()
		}
		fields[key] = json.RawMessage(value)
	}
	normalized, err := json.Marshal(fields)
	if err != nil || strictjson.Decode(normalized, &args.actionsJobLog) != nil {
		return args, invalidArguments()
	}
	if client.ValidateActionsJobLogOptions(args.actionsJobLog) != nil {
		return args, invalidArguments()
	}
	return args, nil
}

// MCP JSON Schema integers may use decimals or exponents. After strict JSON
// validation, normalize without floating point or exponent-sized allocation.
func exactActionsJobLogInteger(value string) (string, bool) {
	if value == "" || value[0] != '-' && (value[0] < '0' || value[0] > '9') {
		return "", false
	}
	coefficient := value
	var exponent int64
	if at := strings.IndexAny(value, "eE"); at >= 0 {
		coefficient = value[:at]
		e, err := strconv.ParseInt(value[at+1:], 10, 32)
		if err != nil || e < -4096 || e > 4096 {
			return "", false
		}
		exponent = e
	}
	negative := coefficient[0] == '-'
	if negative {
		coefficient = coefficient[1:]
	}
	digits := coefficient
	if at := strings.IndexByte(coefficient, '.'); at >= 0 {
		digits = coefficient[:at] + coefficient[at+1:]
		exponent -= int64(len(coefficient) - at - 1)
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return "0", true
	}
	if exponent < 0 {
		drop := -exponent
		if drop >= int64(len(digits)) || strings.Trim(digits[int64(len(digits))-drop:], "0") != "" {
			return "", false
		}
		digits, exponent = digits[:int64(len(digits))-drop], 0
	}
	if int64(len(digits))+exponent > 19 {
		return "", false
	}
	digits += strings.Repeat("0", int(exponent))
	if negative {
		digits = "-" + digits
	}
	i, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return "", false
	}
	return strconv.FormatInt(i, 10), true
}

func actionsJobLogDefinition() definition {
	return definition{"actions_job_log_read", "Read one GitHub Actions job log of the bound project repository without downloading it yourself. Without offset: windows around failure lines (##[error], FAILURE:, What went wrong, FAILED, error:) — the earliest two and latest four — plus the last 40 lines, with byte offsets; offsets of other failure windows are listed. The end of the log is read first; when a log is too big or slow to scan in time, the answer still has the final failures and resume_offset, the first unscanned byte: pass it as scan_from to scan the rest for failures, or as offset to page it. With offset: up to 32 KiB of whole lines from that byte offset and next_offset to continue. Whole lines can have their displayed text clipped to 400 bytes. If a line does not fit the bounded page read, actions_job_log_line_exceeds_page_window means there is no next offset. Stop paging on that result or a non-advancing next_offset; do not guess an offset. The log is streamed, never stored; one read at a time per instance, shared with the other Actions diagnostics. Read-only: no rerun, cancellation or CI verdict. Find job IDs with actions_run_read.", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"job_id"}, "properties": map[string]any{"job_id": map[string]any{"type": "integer", "minimum": 1}, "offset": map[string]any{"type": "integer", "minimum": 0}, "scan_from": map[string]any{"type": "integer", "minimum": 0}}}}
}
