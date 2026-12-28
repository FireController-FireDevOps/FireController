package mcpadapter

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestActionsDiagnosticMCPStrictReadArgumentsAndBudget(t *testing.T) {
	for _, raw := range []string{`{}`, `{"age_hours":1,"limit":1}`, `{"age_hours":720,"limit":20}`} {
		args, err := actionsDiagnosticArguments(json.RawMessage(raw))
		if err != nil {
			t.Fatal(raw, args, err)
		}
	}
	for _, raw := range []string{`null`, `[]`, `{"limit":null}`, `{"limit":0}`, `{"limit":21}`, `{"age_hours":0}`, `{"age_hours":721}`, `{"age_hours":1.5}`, `{"limit":1,"limit":2}`, `{"repository":"foreign/repo"}`, `{"cancel":true}`, `{"Limit":1}`, `{"limit":"1"}`} {
		if _, err := actionsDiagnosticArguments(json.RawMessage(raw)); err == nil {
			t.Fatal("unsafe selector accepted", raw)
		}
	}
	definition := actionsDiagnosticDefinition()
	if definition.name != "actions_liveness_read" || definition.schema["additionalProperties"] != false {
		t.Fatal("diagnostic discovery changed", definition)
	}
}

func TestActionsDispatchContextIncludesBootstrapAndRead(t *testing.T) {
	for _, tool := range []string{"actions_liveness_read", "actions_run_read", "actions_job_log_read"} {
		t.Run(tool, func(t *testing.T) {
			start := time.Now()
			ctx, cancel, limit := toolDispatchContext(context.Background(), nil, tool, 5*time.Second)
			defer cancel()
			deadline, ok := ctx.Deadline()
			want := client.ActionsDiagnosticCommandBudget()
			if !ok || limit != want || deadline.Before(start.Add(want)) || deadline.After(time.Now().Add(want)) {
				t.Fatalf("unexpected dispatch context deadline %v, configured %v, want %v", deadline, limit, want)
			}
			parent, parentCancel := context.WithTimeout(context.Background(), time.Second)
			defer parentCancel()
			child, childCancel, _ := toolDispatchContext(parent, nil, tool, 5*time.Second)
			defer childCancel()
			parentDeadline, _ := parent.Deadline()
			if childDeadline, ok := child.Deadline(); !ok || childDeadline != parentDeadline {
				t.Fatalf("dispatch did not preserve the earlier caller deadline: %v", childDeadline)
			}
		})
	}
}

func TestActionsMCPDecodesExactJSONIntegers(t *testing.T) {
	live, err := actionsDiagnosticArguments(json.RawMessage(`{"age_hours":2.0,"limit":1e1}`))
	if err != nil || live.actionsDiagnostic.AgeHours != 2 || live.actionsDiagnostic.Limit != 10 {
		t.Fatal(live.actionsDiagnostic, err)
	}
	run, err := actionsRunDiagnosticArguments(json.RawMessage(`{"run_id":9007199254740993.0,"run_attempt":20e-1,"limit":2.0}`))
	if err != nil || run.actionsRunDiagnostic.RunID != 9007199254740993 || run.actionsRunDiagnostic.RunAttempt != 2 || run.actionsRunDiagnostic.Limit != 2 {
		t.Fatal(run.actionsRunDiagnostic, err)
	}
	job, err := actionsJobLogArguments(json.RawMessage(`{"job_id":9223372036854775807.0,"offset":0.0}`))
	if err != nil || job.actionsJobLog.JobID != 9223372036854775807 || job.actionsJobLog.Offset == nil || *job.actionsJobLog.Offset != 0 || job.actionsJobLog.ScanFrom != nil {
		t.Fatal(job.actionsJobLog, err)
	}
	for _, zero := range []string{"0e8193", "-0.000E-99999999999999999"} {
		job, err := actionsJobLogArguments(json.RawMessage(`{"job_id":1,"offset":` + zero + "}"))
		if err != nil || job.actionsJobLog.Offset == nil || *job.actionsJobLog.Offset != 0 {
			t.Fatal(zero, job.actionsJobLog, err)
		}
	}
	for _, raw := range []string{
		`{"job_id":9223372036854775808.0}`,
		`{"job_id":1.00000000000000000000000001}`,
		`{"job_id":1,"offset":0.0,"scan_from":0e1}`,
		`{"job_id":1,"offset":-1.0}`,
		`{"job_id":1,"offset":null}`,
		`{"job_id":1,"offset":"0"}`,
		`{"job_id":1,"offset":0,"offset":0.0}`,
		`{"job_id":1e99999999999999999}`,
	} {
		if _, err := actionsJobLogArguments(json.RawMessage(raw)); err == nil {
			t.Fatal("accepted invalid selector", raw)
		}
	}
}
