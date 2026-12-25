package reviewexec

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type jobLogTransportReader struct {
	*actionsDiagnosticTestReader
	calls        atomic.Int64
	lastScanFrom atomic.Int64
}

func (r *jobLogTransportReader) ReadActionsJobLog(_ context.Context, repo string, repoID, job, offset, scanFrom int64) (reviewprovider.ActionsJobLog, error) {
	r.lastScanFrom.Store(scanFrom)
	r.calls.Add(1)
	if repoID != 801 || repo != "owner/repo" || job != 51 || scanFrom != -1 && scanFrom != 0 && scanFrom != 24 {
		return reviewprovider.ActionsJobLog{}, context.Canceled
	}
	answer := reviewprovider.ActionsJobLog{JobID: job, TotalBytes: 36, NextOffset: -1, ResumeOffset: -1}
	if offset >= 0 {
		answer.Page = []reviewprovider.ActionsJobLogLine{{Offset: offset, Text: "ordinary output"}}
		switch offset {
		case 4:
			answer.TotalBytes = 20
		case 5:
			answer.Page = nil
			answer.Truncated = true
			answer.NextOffset = 24
		case 10:
			answer.Page[0].Text = "first output"
			answer.NextOffset = 24
		case 24:
			answer.Page[0].Text = "next output"
		}
		if len(answer.Page) > 0 {
			answer.ScannedBytes = int64(len(answer.Page[0].Text)) + 1 // LF
			if offset == 10 {
				answer.ScannedBytes++ // The first line's CRLF ends at the next cursor.
			}
		}
	} else {
		answer.Tail = []reviewprovider.ActionsJobLogLine{{Offset: 24, Text: "ordinary last line"}}
		switch scanFrom {
		case 0:
			answer.Tail = []reviewprovider.ActionsJobLogLine{{Offset: 0, Text: "ordinary initial output"}}
			answer.ScannedBytes = 24
			answer.ResumeOffset = 24
		case 24:
			answer.Tail = []reviewprovider.ActionsJobLogLine{{Offset: 24, Text: "next output"}}
			answer.ScannedBytes = 12
		}
	}
	return answer, nil
}

func TestActionsJobLogCLIAndMCPPagedReadAndAnonymousDenial(t *testing.T) {
	f, _, base := diagnosticSetup(t)
	reader := &jobLogTransportReader{actionsDiagnosticTestReader: base}
	session, path, _ := actionsTransportHarness(t, f, reader)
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

func TestActionsJobLogCLIMCPContinueOrdinaryPage(t *testing.T) {
	f, _, base := diagnosticSetup(t)
	reader := &jobLogTransportReader{actionsDiagnosticTestReader: base}
	session, path, _ := actionsTransportHarness(t, f, reader)
	mcpPage := func(offset int64) client.ActionsJobLog {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "actions_job_log_read", Arguments: map[string]any{"job_id": 51, "offset": offset},
		})
		if err != nil || result == nil || result.IsError {
			t.Fatalf("read project log page: %v", err)
		}
		body, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var answer client.ActionsJobLog
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatal(err)
		}
		return answer
	}
	cliPage := func(offset int64) client.ActionsJobLog {
		t.Helper()
		var out, diag bytes.Buffer
		code := cli.RunContext(t.Context(), []string{
			"--profiles-file", path, "--profile", "chosen", "reviews", "actions-job-log",
			"--job", "51", "--offset", strconv.FormatInt(offset, 10),
		}, nil, &out, &diag)
		var answer client.ActionsJobLog
		if code != 0 || json.Unmarshal(out.Bytes(), &answer) != nil {
			t.Fatal("read ordinary CLI job-log page", code)
		}
		return answer
	}
	for _, read := range []func(int64) client.ActionsJobLog{mcpPage, cliPage} {
		empty := read(5)
		if empty.Page == nil || empty.Page.Text != "" || empty.ScannedBytes != 0 || !empty.Truncated || empty.NextOffset == nil || *empty.NextOffset != 24 {
			t.Fatalf("empty page lost its continuation: %+v", empty)
		}
		afterEmpty := read(*empty.NextOffset)
		if afterEmpty.Page == nil || afterEmpty.Page.Offset != 24 || afterEmpty.Page.Text != "next output" || afterEmpty.ScannedBytes != 12 {
			t.Fatalf("empty page continuation skipped next line: %+v", afterEmpty)
		}
		first := read(10)
		if first.Page == nil || first.Page.Offset != 10 || first.ScannedBytes != 14 || first.NextOffset == nil || *first.NextOffset != 24 {
			t.Fatal("first page did not retain its continuation")
		}
		next := read(*first.NextOffset)
		if next.Page == nil || next.Page.Offset != 24 || next.TotalBytes == nil || next.Page.Offset+next.ScannedBytes != *next.TotalBytes || next.NextOffset != nil {
			t.Fatal("continued page did not start at the first omitted line")
		}
		raw, err := json.Marshal(next.Page)
		if err != nil || !bytes.Contains(raw, []byte("next output")) {
			t.Fatal("continued page lost the first omitted line")
		}
	}
}

func TestActionsJobLogHTTPRequiresNonNullSelectors(t *testing.T) {
	f, _, base := diagnosticSetup(t)
	reader := &jobLogTransportReader{actionsDiagnosticTestReader: base}
	actionsTransportHarness(t, f, reader)
	mux := http.NewServeMux()
	f.e.Register(mux)
	path := "/api/v1/projects/" + attemptProject + "/reviews/actions-job-log/observe"
	for _, tc := range []struct {
		body         string
		wantStatus   int
		wantCalls    int64
		wantText     string
		wantScanFrom int64
	}{
		{`{"job_id":51,"offset":null}`, http.StatusBadRequest, 0, "validation_failed", -1},
		{`{"job_id":51,"scan_from":null}`, http.StatusBadRequest, 0, "validation_failed", -1},
		{`{"job_id":51,"offset":0,"scan_from":0}`, http.StatusBadRequest, 0, "validation_failed", -1},
		{`{"job_id":51}`, http.StatusOK, 1, "ordinary last line", -1},
		{`{"job_id":51,"offset":0}`, http.StatusOK, 2, "ordinary output", -1},
		{`{"job_id":51,"scan_from":0}`, http.StatusOK, 3, "ordinary initial output", 0},
	} {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
		request.Header.Set("Authorization", "Bearer "+f.reader)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, request)
		if w.Code == http.StatusOK && reader.lastScanFrom.Load() != tc.wantScanFrom {
			t.Fatalf("%s: scan_from=%d want=%d", tc.body, reader.lastScanFrom.Load(), tc.wantScanFrom)
		}
		if w.Code != tc.wantStatus || !strings.Contains(w.Body.String(), tc.wantText) || reader.calls.Load() != tc.wantCalls {
			t.Fatalf("%s: got status=%d body=%s provider calls=%d", tc.body, w.Code, w.Body, reader.calls.Load())
		}
	}
}

func TestActionsJobLogHTTPResumesFromReturnedExcerptCursor(t *testing.T) {
	f, _, base := diagnosticSetup(t)
	reader := &jobLogTransportReader{actionsDiagnosticTestReader: base}
	actionsTransportHarness(t, f, reader)
	mux := http.NewServeMux()
	f.e.Register(mux)
	path := "/api/v1/projects/" + attemptProject + "/reviews/actions-job-log/observe"
	read := func(from int64) client.ActionsJobLog {
		t.Helper()
		body := `{"job_id":51,"scan_from":` + strconv.FormatInt(from, 10) + `}`
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+f.reader)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, request)
		var answer client.ActionsJobLog
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil || reader.lastScanFrom.Load() != from {
			t.Fatalf("scan from %d: HTTP %d, provider offset %d", from, w.Code, reader.lastScanFrom.Load())
		}
		return answer
	}
	first := read(0)
	if first.ResumeOffset == nil || *first.ResumeOffset != 24 || first.Tail == nil || first.Tail.Offset != 0 || first.Tail.Text != "ordinary initial output" || first.ScannedBytes != 24 {
		t.Fatalf("missing exact fixture cursor: %+v", first)
	}
	resumed := read(*first.ResumeOffset)
	if resumed.ResumeOffset != nil || resumed.Tail == nil || resumed.Tail.Offset != 24 || resumed.Tail.Text != "next output" || resumed.ScannedBytes != 12 || reader.calls.Load() != 2 {
		t.Fatalf("unexpected resumed excerpt: %+v", resumed)
	}
}

type diagnosticCanceledBody struct {
	cancel   context.CancelFunc
	deadline <-chan struct{}
	timedOut chan<- struct{}
}

type diagnosticDeadlineRecorder struct {
	*httptest.ResponseRecorder
	readInterrupted chan struct{}
}

func (r diagnosticDeadlineRecorder) SetReadDeadline(time.Time) error {
	close(r.readInterrupted)
	return nil
}

func (b diagnosticCanceledBody) Read([]byte) (int, error) {
	b.cancel()
	watchdog := time.NewTimer(2 * time.Second)
	defer watchdog.Stop()
	select {
	case <-b.deadline:
		return 0, context.Canceled
	case <-watchdog.C:
		close(b.timedOut)
		return 0, context.DeadlineExceeded
	}
}

func TestActionsDiagnosticHTTPDistinguishesCanceledAndMalformedBodies(t *testing.T) {
	f, _, _ := diagnosticSetup(t)
	for name, handler := range map[string]http.HandlerFunc{
		"liveness": f.e.actionsDiagnosticHTTP,
		"attempt":  f.e.actionsRunDiagnosticHTTP,
		"log":      f.e.actionsJobLogHTTP,
	} {
		t.Run(name, func(t *testing.T) {
			for _, canceled := range []bool{false, true} {
				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{"))
				req.SetPathValue("project_id", attemptProject)
				req.Header.Set("Authorization", "Bearer "+f.reader)
				want, code := http.StatusBadRequest, "validation_failed"
				w := diagnosticDeadlineRecorder{httptest.NewRecorder(), make(chan struct{})}
				timedOut := make(chan struct{})
				if canceled {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					f.e.resultWaitLifetime = ctx
					req.Body = io.NopCloser(diagnosticCanceledBody{cancel: cancel, deadline: w.readInterrupted, timedOut: timedOut})
					want, code = http.StatusServiceUnavailable, "actions_diagnostic_unavailable"
				}
				handler(w, req)
				f.e.resultWaitLifetime = nil
				if canceled {
					select {
					case <-timedOut:
						t.Fatal("body read escaped through the fixture watchdog, not the read interruption")
					default:
					}
					select {
					case <-w.readInterrupted:
					default:
						t.Fatal("cancellation did not interrupt the body read")
					}
				}
				if w.Code != want || !strings.Contains(w.Body.String(), code) {
					t.Fatalf("canceled=%t status=%d body=%s", canceled, w.Code, w.Body.String())
				}
			}
		})
	}
}
