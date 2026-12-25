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
		before := time.Now()
		ctx, cancel, budget := toolDispatchContext(context.Background(), name, 0)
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
