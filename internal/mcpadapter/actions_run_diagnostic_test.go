package mcpadapter

import (
	"encoding/json"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestActionsRunDiagnosticMCPStrictArgumentsAndBudget(t *testing.T) {
	for _, raw := range []string{`{"run_id":50,"run_attempt":2}`, `{"run_id":50,"run_attempt":2,"limit":20}`} {
		args, err := actionsRunDiagnosticArguments(json.RawMessage(raw))
		if err != nil || toolCallBudget("actions_run_read", args) < client.ActionsDiagnosticBudget {
			t.Fatal(raw, args, err)
		}
	}
	args, err := actionsRunDiagnosticArguments(json.RawMessage(`{"run_id":50,"run_attempt":2,"wait_seconds":180}`))
	if err != nil || args.actionsRunDiagnostic.WaitSeconds != 180 || toolCallBudget("actions_run_read", args) < client.ActionsRunBudget(180) {
		t.Fatal(args, err)
	}
	for _, raw := range []string{`{"run_id":50,"run_attempt":2,"wait_seconds":-1}`, `{"run_id":50,"run_attempt":2,"wait_seconds":901}`, `{"run_id":50,"run_attempt":2,"wait_seconds":null}`, `{}`, `null`, `[]`, `{"run_id":50}`, `{"run_id":null,"run_attempt":2}`, `{"run_id":50,"run_attempt":0}`, `{"run_id":50,"run_attempt":2,"limit":0}`, `{"run_id":50,"run_attempt":2,"limit":21}`, `{"run_id":50,"run_attempt":2,"limit":null}`, `{"run_id":50,"run_attempt":2,"run_id":51}`, `{"run_id":50,"run_attempt":2,"repository":"foreign/repo"}`, `{"run_id":50,"run_attempt":2,"cancel":true}`, `{"run_id":50,"run_attempt":2.5}`} {
		if _, err := actionsRunDiagnosticArguments(json.RawMessage(raw)); err == nil {
			t.Fatal("unsafe args accepted", raw)
		}
	}
}
