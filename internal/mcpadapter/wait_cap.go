package mcpadapter

import (
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Public MCP waits are bounded below host timeouts; the caller can explicitly
// continue an interrupted read with the same cursor or retained identity.
const mcpWaitCeilingSeconds = 180
const maxSourceToolWaitSeconds = 60

func toolWaitDefault(clientDefault int) int { return min(clientDefault, mcpWaitCeilingSeconds) }

// Cap after the original strict parser, never normalize untrusted raw JSON:
// duplicate, unknown, malformed, oversize fields must still be rejected.
func capParsedToolWait(name string, args arguments) (arguments, int) {
	if name == "actions_run_read" && args.actionsRunDiagnostic.WaitSeconds > mcpActionsWaitCeilingSeconds {
		requested := args.actionsRunDiagnostic.WaitSeconds
		args.actionsRunDiagnostic.WaitSeconds = mcpActionsWaitCeilingSeconds
		return args, requested
	}
	if name == "wait_for_messages" {
		requested := args.messageWaitSeconds
		if requested > mcpWaitCeilingSeconds {
			args.messageWaitSeconds = mcpWaitCeilingSeconds
			return args, requested
		}
		return args, 0
	}
	switch name {
	case "review_start", "review_selection_read", "review_request", "review_operation_read",
		"review_source_refresh", "review_checkpoint_publish", "review_checkpoint_recover", "wait_for_ci", "wait_for_reviews":
	default:
		return args, 0
	}
	requested := args.reviewSourceWait
	if requested <= mcpWaitCeilingSeconds {
		return args, 0
	}
	args.reviewSourceWait = mcpWaitCeilingSeconds
	if args.operationStatus != nil {
		copy := *args.operationStatus
		copy.WaitSeconds = args.reviewSourceWait
		args.operationStatus = &copy
	}
	return args, requested
}

func noteWaitCap(response *mcp.CallToolResult, requested int) *mcp.CallToolResult {
	return noteToolWaitCap("", response, requested)
}
func noteToolWaitCap(name string, response *mcp.CallToolResult, requested int) *mcp.CallToolResult {
	ceiling := mcpWaitCeilingSeconds
	if name == "actions_run_read" {
		ceiling = mcpActionsWaitCeilingSeconds
	}
	if response == nil || response.IsError || requested == 0 {
		return response
	}
	data, err := json.Marshal(response.StructuredContent)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(data, &fields) != nil || fields == nil {
		return response
	}
	// RawMessage preserves exact integer lexemes and the original payload's
	// precision instead of decoding retained IDs and revisions through float64.
	note, err := json.Marshal(map[string]any{
		"requested_seconds": requested, "applied_seconds": ceiling,
		"next_action": fmt.Sprintf("MCP applies a policy ceiling of %d seconds (applied_seconds); the remaining caller deadline can shorten the forwarded wait further. If nothing changed, continue waiting with the returned cursor, observation key or original operation identity. The CLI supports waits up to %d seconds.", ceiling, maxToolWaitSeconds),
	})
	if err != nil {
		return response
	}
	fields["wait_capped"] = note
	return result(fields, false)
}
