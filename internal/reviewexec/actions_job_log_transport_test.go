package reviewexec

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/benhook1013/FireController/internal/cli"
	"github.com/benhook1013/FireController/internal/client"
	"github.com/benhook1013/FireController/internal/reviewprovider"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type jobLogTransportReader struct {
	*actionsDiagnosticTestReader
	calls atomic.Int64
}

func (r *jobLogTransportReader) ReadActionsJobLog(_ context.Context, repo string, repoID, job, offset, scanFrom int64) (reviewprovider.ActionsJobLog, error) {
	r.calls.Add(1)
	if repoID != 801 || repo != "owner/repo" || job != 51 || scanFrom != -1 {
		return reviewprovider.ActionsJobLog{}, context.Canceled
	}
	answer := reviewprovider.ActionsJobLog{JobID: job, TotalBytes: 48, NextOffset: -1, ResumeOffset: -1}
	if offset >= 0 {
		answer.Page = []reviewprovider.ActionsJobLogLine{{Offset: offset, Text: "ordinary output"}}
	} else {
		answer.Tail = []reviewprovider.ActionsJobLogLine{{Offset: 24, Text: "ordinary last line"}}
	}
	return answer, nil
}

func TestActionsJobLogCLIAndMCPPagedReadAndAnonymousDenial(t *testing.T) {
	f, _, base := diagnosticSetup(t)
	reader := &jobLogTransportReader{actionsDiagnosticTestReader: base}
	session, path := actionsTransportHarness(t, f, reader)
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "actions_job_log_read", Arguments: map[string]any{"job_id": 51, "offset": 4}})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	body, _ := json.Marshal(result.StructuredContent)
	var answer client.ActionsJobLog
	if json.Unmarshal(body, &answer) != nil || answer.Page == nil || answer.Page.Offset != 4 || answer.JobID != 51 || answer.NextOffset != nil {
		t.Fatal(string(body))
	}
	var out, diag bytes.Buffer
	if code := cli.RunContext(t.Context(), []string{"--profiles-file", path, "--profile", "chosen", "reviews", "actions-job-log", "--job", "51"}, nil, &out, &diag); code != 0 || !strings.Contains(out.String(), "ordinary last line") {
		t.Fatal(code, out.String(), diag.String())
	}
	m := http.NewServeMux()
	f.e.Register(m)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+attemptProject+"/reviews/actions-job-log/observe", strings.NewReader(`{"job_id":51}`)))
	if w.Code != http.StatusUnauthorized || reader.calls.Load() != 2 {
		t.Fatal(w.Code, reader.calls.Load())
	}
}
