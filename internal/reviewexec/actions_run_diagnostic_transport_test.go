package reviewexec

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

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
	reader.readRun = func(_ context.Context, repo string, id, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
		facts := diagnosticRunFacts(repo, id, runID, attempt)
		facts.Jobs[2].Name = "executing\tlinux\r\nunit"
		return facts, nil
	}
	session, path, _ := actionsTransportHarness(t, f, reader)
	before := actionsTransportNativeCounts(t, f)
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "actions_run_read", Arguments: map[string]any{"run_id": 50, "run_attempt": 2, "limit": 1}})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	var observed client.ActionsRunDiagnostic
	if err := json.Unmarshal(raw, &observed); err != nil || observed.ProjectID != attemptProject || observed.RepositoryID != 801 || observed.Total != 3 || observed.Omitted != 2 || len(observed.Jobs) != 1 || observed.Jobs[0].ID != 1 || observed.Jobs[0].Name != "executing linux unit" || observed.Run.RunAttempt != 2 {
		t.Fatal(string(raw), err)
	}
	var out, diag bytes.Buffer
	code := cli.RunContext(t.Context(), []string{"--profiles-file", path, "--profile", "chosen", "reviews", "actions-run", "--run", "50", "--attempt", "2"}, nil, &out, &diag)
	var command client.ActionsRunDiagnostic
	if code != 0 || diag.Len() != 0 || json.Unmarshal(out.Bytes(), &command) != nil || command.ProjectID != observed.ProjectID || command.Total != 3 || command.Pending != 1 || command.Running != 1 || command.Completed != 1 || command.Limit != 10 || command.Omitted != 0 || len(command.Jobs) != 3 || command.Jobs[0].ID != observed.Jobs[0].ID || command.Jobs[0].Name != observed.Jobs[0].Name {
		t.Fatal(code, out.String(), diag.String())
	}
	for _, raw := range []string{
		`{"run_id":50,"run_attempt":2,"limit":null}`,
		`{"run_id":50,"run_attempt":2,"limit":0}`,
		`{"run_id":50,"run_attempt":2,"limit":21}`,
		`{"run_id":50,"run_attempt":2,"repository":"foreign/repo"}`,
		`{"run_id":50,"run_attempt":2,"limit":1,"limit":2}`,
	} {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "actions_run_read", Arguments: json.RawMessage(raw)})
		if err != nil || !result.IsError {
			t.Fatal(raw, result, err)
		}
	}
	if reader.runCalls.Load() != 2 || reader.scans.Load() != 0 || reader.calls.Load() != 0 || actionsTransportNativeCounts(t, f) != before || before[2] != 0 || before[3] != 0 {
		t.Fatal("explicit read retried, expanded provider work or wrote native state", reader.runCalls.Load(), reader.calls.Load())
	}
}

func TestActionsRunDiagnosticTransportFitsEscapedJobNames(t *testing.T) {
	f, _, reader := runDiagnosticSetup(t)
	name := strings.Repeat("<", 255) // encoding/json expands all 255 bytes sixfold.
	reader.readRun = func(_ context.Context, repo string, id, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
		facts := diagnosticRunFacts(repo, id, runID, attempt)
		job := facts.Jobs[0] // A completed job with both timestamps.
		job.Name = name
		facts.Jobs = make([]reviewprovider.ActionsJob, 20)
		for i := range facts.Jobs {
			job.ID, job.CheckRunID = int64(i+1), int64(i+101)
			facts.Jobs[i] = job
		}
		return facts, nil
	}
	session, _, _ := actionsTransportHarness(t, f, reader)
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "actions_run_read", Arguments: map[string]any{"run_id": 50, "run_attempt": 2, "limit": 20}})
	if err != nil || result.IsError {
		t.Fatalf("typed client rejected the fitted response: %v %v", result, err)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var got client.ActionsRunDiagnostic
	if err = json.Unmarshal(raw, &got); err != nil || len(raw)+1 > actionsDiagnosticBytes || got.Limit != 20 || got.Total != 20 ||
		got.Completed != 20 || len(got.Jobs) == 0 || len(got.Jobs) >= 20 || got.Omitted != 20-len(got.Jobs) || reader.runCalls.Load() != 1 {
		t.Fatalf("escaped response was not compacted correctly: bytes=%d jobs=%d omitted=%d total=%d err=%v", len(raw)+1, len(got.Jobs), got.Omitted, got.Total, err)
	}
	for i, job := range got.Jobs {
		if job.ID != int64(i+1) || job.Name != name || job.StartedAt == "" || job.CompletedAt == "" {
			t.Fatalf("retained job facts changed for index %d", i)
		}
	}
	next := got.Jobs[len(got.Jobs)-1]
	next.ID++
	next.CheckRunID++
	got.Jobs = append(got.Jobs, next)
	got.Omitted--
	raw, err = json.Marshal(got)
	if err != nil || len(raw)+1 <= actionsDiagnosticBytes {
		t.Fatalf("another whole job should exceed the HTTP budget: bytes=%d err=%v", len(raw)+1, err)
	}
}
