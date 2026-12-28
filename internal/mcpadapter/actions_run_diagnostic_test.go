package mcpadapter

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/google/jsonschema-go/jsonschema"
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

func TestActionsDispatchBudgetAndAdmissionPools(t *testing.T) {
	remote := &remoteMCP{waits: make(chan struct{}, remoteWaits), actionsReads: make(chan struct{}, remoteActionsReads)}
	for _, name := range []string{"actions_liveness_read", "actions_run_read", "actions_job_log_read"} {
		before := time.Now()
		budget, _ := toolWaitBudgets(name, arguments{})
		ctx, cancel := toolCallContext(context.Background(), nil, budget)
		after := time.Now()
		deadline, ok := ctx.Deadline()
		cancel()
		if !ok || budget != client.ActionsDiagnosticCommandBudget() ||
			budget < client.ActionsDiagnosticBudget+10*time.Second ||
			deadline.Before(before.Add(budget)) || deadline.After(after.Add(budget)) {
			t.Fatalf("%s: dispatch budget=%s assigned deadline=%s", name, budget, deadline)
		}
		if got := remote.waitPool(name, budget, false); got != remote.actionsReads || cap(got) != 2 {
			t.Fatalf("%s: Actions did not select its own bounded pool", name)
		}
	}
	if actions, ordinary := remoteWaitOverloaded("actions_job_log_read"), remoteWaitOverloaded("review_source_refresh"); actions.Code != "overloaded" ||
		actions.Action != "Retry the selected read later with the same arguments." ||
		ordinary.Action != "Retry the selected call later with its original arguments and key." {
		t.Fatal(actions, ordinary)
	}
	if remote.waitPool("wait_for_messages", 15*time.Second, false) != remote.waits ||
		remote.waitPool("wait_for_ci", 20*time.Second, false) != remote.waits ||
		remote.waitPool("inbox_events", 15*time.Second, true) != remote.waits ||
		remote.waitPool("inbox_list", 15*time.Second, false) != nil || cap(remote.waits) != 8 {
		t.Fatal("ordinary wait admission changed")
	}
}

func TestActionsJobLogDiscoveryMatchesSelectorExclusivity(t *testing.T) {
	raw, err := json.Marshal(actionsJobLogDefinition().schema)
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{"job_id": 1}, {"job_id": 1, "offset": 0}, {"job_id": 1, "scan_from": 0},
		{"job_id": 1, "offset": 0, "scan_from": 0},
	} {
		encoded, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		want := len(args) < 3
		_, runtimeErr := actionsJobLogArguments(encoded)
		if schemaErr := resolved.Validate(args); (schemaErr == nil) != want || (runtimeErr == nil) != want {
			t.Fatalf("selectors %s: discovery=%v runtime=%v want valid=%v", encoded, schemaErr, runtimeErr, want)
		}
	}
}

func TestActionsRunWaitKeepsDispatchAllowance(t *testing.T) {
	args, err := actionsRunDiagnosticArguments(json.RawMessage(`{"run_id":50,"run_attempt":2,"wait_seconds":70}`))
	if err != nil || args.actionsRunDiagnostic.WaitSeconds != 70 {
		t.Fatal(args, err)
	}
	timeout, _ := toolWaitBudgets("actions_run_read", args)
	ctx, cancel := toolCallContext(t.Context(), nil, timeout)
	deadline, ok := ctx.Deadline()
	budget := time.Until(deadline)
	defer cancel()
	if !ok || timeout != client.ActionsRunBudget(70)+10*time.Second || budget > timeout || budget < timeout-time.Second {
		t.Fatal(budget)
	}
}

func TestActionsWaitCapKeepsExactSelector(t *testing.T) {
	args, err := actionsRunDiagnosticArguments([]byte(`{"run_id":9007199254740993,"run_attempt":2,"wait_seconds":9e2}`))
	if err != nil {
		t.Fatal(err)
	}
	args, requested := capParsedToolWait("actions_run_read", args)
	if requested != 900 || args.actionsRunDiagnostic.WaitSeconds != 70 || args.actionsRunDiagnostic.RunID != 9007199254740993 {
		t.Fatal(requested, args)
	}
	res := noteWaitCap(result(map[string]any{"id": args.actionsRunDiagnostic.RunID}, false), requested, mcpActionsWaitCeilingSeconds)
	b, err := json.Marshal(res.StructuredContent)
	var value struct {
		ID  int64
		Cap struct {
			Applied int `json:"applied_seconds"`
		} `json:"wait_capped"`
	}
	if err != nil || json.Unmarshal(b, &value) != nil || value.ID != 9007199254740993 || value.Cap.Applied != 70 {
		t.Fatal(string(b), err)
	}
	for _, v := range []string{"901", "-1", "null", "70.1", `1,"wait_seconds":2`} {
		if _, err := actionsRunDiagnosticArguments([]byte(`{"run_id":1,"run_attempt":1,"wait_seconds":` + v + `}`)); err == nil {
			t.Fatal(v)
		}
	}
}
