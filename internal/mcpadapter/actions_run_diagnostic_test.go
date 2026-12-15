package mcpadapter

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/client"
)

func TestActionsRunDiagnosticMCPStrictArgumentsAndBudget(t *testing.T) {
	for _, raw := range []string{`{"run_id":50,"run_attempt":2}`, `{"run_id":50,"run_attempt":2,"limit":20}`} {
		args, err := actionsRunDiagnosticArguments(json.RawMessage(raw))
		if err != nil {
			t.Fatal(raw, args, err)
		}
	}
	for _, raw := range []string{`{}`, `null`, `[]`, `{"run_id":50}`, `{"run_id":null,"run_attempt":2}`, `{"run_id":50,"run_attempt":0}`, `{"run_id":50,"run_attempt":2,"limit":0}`, `{"run_id":50,"run_attempt":2,"limit":21}`, `{"run_id":50,"run_attempt":2,"limit":null}`, `{"run_id":50,"run_attempt":2,"run_id":51}`, `{"run_id":50,"run_attempt":2,"repository":"foreign/repo"}`, `{"run_id":50,"run_attempt":2,"cancel":true}`, `{"run_id":50,"run_attempt":2.5}`} {
		if _, err := actionsRunDiagnosticArguments(json.RawMessage(raw)); err == nil {
			t.Fatal("unsafe args accepted", raw)
		}
	}
}

func TestActionsDispatchBudgetAndAdmissionPools(t *testing.T) {
	remote := &remoteMCP{waits: make(chan struct{}, remoteWaits), actionsReads: make(chan struct{}, remoteActionsReads)}
	for _, name := range []string{"actions_liveness_read", "actions_run_read", "actions_job_log_read"} {
		ctx, cancel, budget := toolDispatchContext(t.Context(), name, 0)
		deadline, ok := ctx.Deadline()
		cancel()
		if !ok || budget != client.ActionsDiagnosticCommandBudget() ||
			budget < client.ActionsDiagnosticBudget+10*time.Second ||
			time.Until(deadline) < budget-time.Second {
			t.Fatalf("%s: dispatch budget=%s remaining=%s", name, budget, time.Until(deadline))
		}
		if got := remote.waitPool(name, budget, false); got != remote.actionsReads || cap(got) != 2 {
			t.Fatalf("%s: Actions did not select its own bounded pool", name)
		}
	}
	if remote.waitPool("wait_for_messages", 15*time.Second, false) != remote.waits ||
		remote.waitPool("wait_for_ci", 20*time.Second, false) != remote.waits ||
		remote.waitPool("inbox_events", 15*time.Second, true) != remote.waits ||
		remote.waitPool("inbox_list", 15*time.Second, false) != nil || cap(remote.waits) != 8 {
		t.Fatal("ordinary wait admission changed")
	}
}
