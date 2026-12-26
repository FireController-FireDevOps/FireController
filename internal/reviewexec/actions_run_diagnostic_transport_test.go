package reviewexec

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Real SDK and CLI requests traverse the typed client, authenticated HTTP,
// SQLite authorization and existing source workers. Only the upstream provider
// is controlled; this does not claim a packaged/live GitHub qualification.
func TestActionsRunDiagnosticActualSDKCLIWorkerRead(t *testing.T) {
	f, _, reader := runDiagnosticSetup(t)
	session, path := actionsTransportHarness(t, f, reader)
	before := actionsTransportNativeCounts(t, f)
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "actions_run_read", Arguments: map[string]any{"run_id": 50, "run_attempt": 2, "limit": 1}})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	var observed client.ActionsRunDiagnostic
	if err := json.Unmarshal(raw, &observed); err != nil || observed.ProjectID != attemptProject || observed.RepositoryID != 801 || observed.Total != 3 || observed.Omitted != 2 || len(observed.Jobs) != 1 || observed.Run.RunAttempt != 2 {
		t.Fatal(string(raw), err)
	}
	var out, diag bytes.Buffer
	code := cli.RunContext(t.Context(), []string{"--profiles-file", path, "--profile", "chosen", "reviews", "actions-run", "--run", "50", "--attempt", "2"}, nil, &out, &diag)
	var command client.ActionsRunDiagnostic
	if code != 0 || diag.Len() != 0 || json.Unmarshal(out.Bytes(), &command) != nil || command.ProjectID != observed.ProjectID || command.Total != 3 || command.Pending != 1 || command.Running != 1 || command.Completed != 1 || command.Limit != 10 || command.Omitted != 0 {
		t.Fatal(code, out.String(), diag.String())
	}
	waited, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "actions_run_read", Arguments: map[string]any{"run_id": 50, "run_attempt": 2, "wait_seconds": 1}})
	if err != nil || waited.IsError {
		t.Fatal(waited, err)
	}
	raw, _ = json.Marshal(waited.StructuredContent)
	var timedOut client.ActionsRunDiagnostic
	if err := json.Unmarshal(raw, &timedOut); err != nil || !timedOut.TimedOut || timedOut.Run.Status != "in_progress" {
		t.Fatal(string(raw), err)
	}
	actionsTransportRejectsMalformed(t, session, "actions_run_read")
	if reader.runCalls.Load() != 4 || reader.scans.Load() != 0 || reader.calls.Load() != 0 || actionsTransportNativeCounts(t, f) != before || before[2] != 0 || before[3] != 0 {
		t.Fatal("explicit read retried, expanded provider work or wrote native state", reader.runCalls.Load(), reader.calls.Load())
	}
}

// Check the wire keys independently of both Go packages. Only the observation
// time varies because the engine requires a fresh observation on each read.
func TestActionsRunDiagnosticSameLimitWire(t *testing.T) {
	f, _, reader := runDiagnosticSetup(t)
	base := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	reader.readRun = func(_ context.Context, repo string, id, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
		v := diagnosticRunFacts(repo, id, runID, attempt)
		v.Run.CreatedAt, v.Run.UpdatedAt = base, base
		v.Jobs[0].StartedAt, v.Jobs[0].CompletedAt = base, base
		v.Jobs[1].Status, v.Jobs[1].Conclusion = "completed", "cancelled"
		v.Jobs[1].StartedAt, v.Jobs[1].CompletedAt = base.Add(time.Hour), base
		v.Jobs[2].Name, v.Jobs[2].StartedAt = " build ", base
		return v, nil
	}
	session, path := actionsTransportHarness(t, f, reader)
	before := actionsTransportNativeCounts(t, f)
	const wire = `{
		"project_id":"exec-project-one","repository":"owner/repo","repository_id":801,
		"run":{"id":50,"check_suite_id":300,"workflow_id":301,"run_number":10,"run_attempt":2,
			"head_sha":"cccccccccccccccccccccccccccccccccccccccc","event":"push","status":"in_progress",
			"conclusion":"","created_at":"2025-01-02T03:04:05Z","updated_at":"2025-01-02T03:04:05Z"},
		"limit":2,"total":3,"pending":0,"running":1,"completed":2,"omitted":1,
		"capacity":"unknown","completeness":"non_atomic_attempt_jobs","jobs":[
			{"id":1,"check_run_id":101,"name":" build ","status":"in_progress","conclusion":"",
				"started_at":"2025-01-02T03:04:05Z","completed_at":""},
			{"id":2,"check_run_id":102,"name":"pending","status":"completed","conclusion":"cancelled",
				"started_at":"2025-01-02T04:04:05Z","completed_at":"2025-01-02T03:04:05Z"}]}`
	var want map[string]any
	if err := json.Unmarshal([]byte(wire), &want); err != nil {
		t.Fatal(err)
	}
	check := func(raw []byte, calls int64) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		stamp, _ := got["observed_at"].(string)
		delete(got, "observed_at")
		if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal(string(raw))
		}
		if reader.runCalls.Load() != calls || reader.scans.Load() != 0 || reader.calls.Load() != 0 || actionsTransportNativeCounts(t, f) != before {
			t.Fatal("unexpected provider work or native write")
		}
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "actions_run_read", Arguments: map[string]any{"run_id": 50, "run_attempt": 2, "limit": 2}})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	check(raw, 1)
	var out, diag bytes.Buffer
	if code := cli.RunContext(t.Context(), []string{"--profiles-file", path, "--profile", "chosen", "reviews", "actions-run", "--run", "50", "--attempt", "2", "--limit", "2"}, nil, &out, &diag); code != 0 || diag.Len() != 0 {
		t.Fatal(code, diag.String())
	}
	check(out.Bytes(), 2)
}
