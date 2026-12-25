package jobs_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

// A normal writer with a deterministic notification at the successful
// streaming deadline setup, before the handler starts the first event read.
type wakeStreamLifecycleWriter struct {
	*httptest.ResponseRecorder
	initial           func()
	afterFlush        func()
	beforeFirstFrame  func()
	deadline          time.Time
	readDeadline      time.Time
	writes            int
	clearedAfterFrame bool
}

func (w *wakeStreamLifecycleWriter) SetWriteDeadline(at time.Time) error {
	w.deadline = at
	w.writes++
	if !at.IsZero() && w.beforeFirstFrame != nil {
		callback := w.beforeFirstFrame
		w.beforeFirstFrame = nil
		callback()
	}
	if at.IsZero() && w.Flushed {
		w.clearedAfterFrame = true
	}
	if at.IsZero() && w.initial != nil {
		w.initial()
	}
	return nil
}

func (w *wakeStreamLifecycleWriter) Flush() {
	w.ResponseRecorder.Flush()
	if w.afterFlush != nil {
		w.afterFlush()
	}
}

func lifecycleWakeStreamRequest(t *testing.T, a *testAPI, ctx context.Context, method, project, manager string) *http.Request {
	t.Helper()
	path := "/api/v1/projects/" + project + "/wake/attention"
	head := a.call(http.MethodGet, path+"?host=desktop", manager, "", nil)
	progressOK(t, head, http.StatusOK)
	var snapshot client.HostWakeAttentionPage
	decodeResponse(t, head, &snapshot)
	req := httptest.NewRequestWithContext(ctx, method, path+"/stream?host=desktop&cursor="+url.QueryEscape(snapshot.NextCursor), nil)
	req.Header.Set("Authorization", "Bearer "+manager)
	return req
}

func TestHostWakeHeadNeverStartsAStream(t *testing.T) {
	a, project, _, _, _, _, _ := primaryFixture(t)
	const manager = "wake-lifecycle-manager"
	a.grant(project, manager, "read", "write", "manage")
	jobs.RegisterHostWakeStream(a.mux, a.store, t.Context())
	req := lifecycleWakeStreamRequest(t, a, t.Context(), http.MethodHead, project, manager)
	writer := &wakeStreamLifecycleWriter{ResponseRecorder: httptest.NewRecorder()}
	a.mux.ServeHTTP(writer, req)
	if writer.Code != http.StatusMethodNotAllowed || writer.Header().Get("Allow") != http.MethodGet || writer.writes != 0 {
		t.Fatalf("HEAD status=%d allow=%q deadlines=%d", writer.Code, writer.Header().Get("Allow"), writer.writes)
	}
}

func TestHostWakeStartupCancellationWhileClientConnected(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		name := "daemon-shutdown"
		if disconnect {
			name = "client-disconnect"
		}
		t.Run(name, func(t *testing.T) {
			a, project, _, _, _, _, _ := primaryFixture(t)
			const manager = "wake-startup-manager"
			a.grant(project, manager, "read", "write", "manage")
			shutdown, stop := context.WithCancel(t.Context())
			defer stop()
			clientCtx, closeClient := context.WithCancel(t.Context())
			defer closeClient()
			jobs.RegisterHostWakeStream(a.mux, a.store, shutdown)
			req := lifecycleWakeStreamRequest(t, a, clientCtx, http.MethodGet, project, manager)
			writer := &wakeStreamLifecycleWriter{ResponseRecorder: httptest.NewRecorder(), initial: stop}
			if disconnect {
				writer.initial = closeClient
			}
			a.mux.ServeHTTP(writer, req)
			if disconnect {
				if writer.Body.Len() != 0 || writer.writes != 1 {
					t.Fatalf("client disconnect wrote a response: deadlines=%d body=%q", writer.writes, writer.Body.String())
				}
				return
			}
			if writer.Code != http.StatusServiceUnavailable || !strings.Contains(writer.Body.String(), "stream_unavailable") ||
				writer.deadline.IsZero() || writer.Header().Get("Content-Type") == "text/event-stream" {
				t.Fatalf("pre-frame shutdown status=%d deadline=%v body=%q", writer.Code, writer.deadline, writer.Body.String())
			}
		})
	}
}

func TestHostWakeShutdownAfterFirstFrameKeepsStartedStream(t *testing.T) {
	a, project, _, _, _, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	const manager = "wake-started-manager"
	a.grant(project, manager, "read", "write", "manage")
	shutdown, stop := context.WithCancel(t.Context())
	defer stop()
	jobs.RegisterHostWakeStream(a.mux, a.store, shutdown)
	req := lifecycleWakeStreamRequest(t, a, t.Context(), http.MethodGet, project, manager)
	writer := &wakeStreamLifecycleWriter{ResponseRecorder: httptest.NewRecorder(), afterFlush: stop}
	a.mux.ServeHTTP(writer, req)
	if writer.Code != http.StatusOK || writer.Header().Get("Content-Type") != "text/event-stream" ||
		writer.deadline.IsZero() || !writer.clearedAfterFrame ||
		!strings.HasPrefix(writer.Body.String(), "event: host-wake\n") ||
		!strings.HasSuffix(writer.Body.String(), "\n\n") || strings.Contains(writer.Body.String(), "stream_unavailable") {
		t.Fatalf("started stream status=%d body=%q", writer.Code, writer.Body.String())
	}
}

func (w *wakeStreamLifecycleWriter) SetReadDeadline(at time.Time) error {
	w.readDeadline = at
	return nil
}

func TestHostWakeStreamRejectsOrdinaryRequestBody(t *testing.T) {
	a, project, _, _, _, _, _ := primaryFixture(t)
	const manager = "wake-body-manager"
	a.grant(project, manager, "read", "write", "manage")
	jobs.RegisterHostWakeStream(a.mux, a.store, t.Context())
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		wantStatus := http.StatusBadRequest
		if method == http.MethodHead {
			wantStatus = http.StatusMethodNotAllowed
		}
		t.Run(method, func(t *testing.T) {
			const payload = "ordinary request body"
			req := httptest.NewRequest(method, "/api/v1/projects/"+project+"/wake/attention/stream?host=desktop", strings.NewReader(payload))
			req.Header.Set("Authorization", "Bearer "+manager)
			writer := &wakeStreamLifecycleWriter{ResponseRecorder: httptest.NewRecorder()}
			a.mux.ServeHTTP(writer, req)
			remaining, err := io.ReadAll(req.Body)
			if err != nil || string(remaining) != payload {
				t.Fatal("handler consumed ordinary request content", err)
			}
			if writer.Code != wantStatus || writer.Header().Get("Connection") != "close" ||
				writer.Header().Get("Content-Type") == "text/event-stream" || writer.Flushed ||
				writer.readDeadline.IsZero() || writer.deadline.IsZero() {
				t.Fatalf("body rejection: status=%d headers=%v flushed=%v", writer.Code, writer.Header(), writer.Flushed)
			}
			if method == http.MethodHead && writer.Header().Get("Allow") != http.MethodGet {
				t.Fatal("body-bearing HEAD lost the GET-only route contract")
			}
		})
	}
}

func TestHostWakeShutdownWhileFirstFrameIsBeingPrepared(t *testing.T) {
	a, project, _, _, _, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	const manager = "wake-preparing-frame-manager"
	a.grant(project, manager, "read", "write", "manage")
	shutdown, stop := context.WithCancel(t.Context())
	defer stop()
	jobs.RegisterHostWakeStream(a.mux, a.store, shutdown)
	req := lifecycleWakeStreamRequest(t, a, t.Context(), http.MethodGet, project, manager)
	writer := &wakeStreamLifecycleWriter{ResponseRecorder: httptest.NewRecorder(), beforeFirstFrame: stop}
	a.mux.ServeHTTP(writer, req)
	if writer.Code != http.StatusServiceUnavailable || writer.Flushed || writer.deadline.IsZero() ||
		!strings.Contains(writer.Body.String(), "stream_unavailable") {
		t.Fatalf("unexpected first-frame shutdown response: status=%d, body=%q", writer.Code, writer.Body.String())
	}
}
