package reviewexec

import (
	"context"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
	mux := http.NewServeMux()
	f.e.Register(mux)
	for _, route := range []string{"actions-liveness", "actions-run", "actions-job-log"} {
		t.Run(route, func(t *testing.T) {
			for _, canceled := range []bool{false, true} {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+attemptProject+"/reviews/"+route+"/observe", strings.NewReader("{"))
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
				mux.ServeHTTP(w, req)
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
