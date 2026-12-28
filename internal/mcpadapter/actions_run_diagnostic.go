package mcpadapter

import (
	"encoding/json"
	"fmt"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func actionsRunDiagnosticArguments(raw json.RawMessage) (arguments, error) {
	var args arguments
	fields, err := actionsIntegerArguments(raw, &args.actionsRunDiagnostic)
	if err != nil {
		return args, err
	}
	if _, supplied := fields["limit"]; supplied && args.actionsRunDiagnostic.Limit == 0 {
		return args, invalidArguments()
	}
	if client.ValidateActionsRunDiagnosticOptions(args.actionsRunDiagnostic) != nil {
		return args, invalidArguments()
	}
	return args, nil
}

const mcpActionsWaitCeilingSeconds = 70

func actionsRunDiagnosticDefinition() definition {
	return definition{"actions_run_read", fmt.Sprintf("Read jobs for an exact Actions run attempt. This read-only diagnostic covers the bound project repository, including obsolete heads. Requires expected run_attempt; a rerun or changed identity/status refuses rather than silently switching. Shares existing source workers and the one-shot diagnostic permit; at most 10 GETs in 15 seconds per read, compact counts/rows with omissions. Non-atomic observed job states are not a process heartbeat or proof of death, capacity, required CI or recovery authority. To hear when the run ends, set wait_seconds instead of rereading: it returns as soon as GitHub reports the end, or the latest state with timed_out. MCP caps longer waits at %d seconds and reports wait_capped. For a job's log use actions_job_log_read. No runner names, recurring scan, automatic retry, cancellation or restart. See docs/provider-observations.md.", mcpActionsWaitCeilingSeconds), map[string]any{"type": "object", "additionalProperties": false, "required": []string{"run_id", "run_attempt"}, "properties": map[string]any{"run_id": map[string]any{"type": "integer", "minimum": 1}, "run_attempt": map[string]any{"type": "integer", "minimum": 1}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 20}, "wait_seconds": map[string]any{"type": "integer", "minimum": 0, "maximum": maxToolWaitSeconds, "default": 0}}}}
}
