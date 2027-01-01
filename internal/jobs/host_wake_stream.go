package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// RegisterHostWakeStream keeps manager-only attention separate from the public
// worker/project feeds; the shared core loop owns commit hints and replay.
func RegisterHostWakeStream(mux apiroutes.Registrar, store *core.Store, shutdown context.Context) {
	apiroutes.Private(mux).HandleFunc("GET /api/v1/projects/{project_id}/wake/attention/stream", func(w http.ResponseWriter, r *http.Request) {
		requestCtx := r.Context()
		controller := http.NewResponseController(w)
		hasBody := r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.Body != nil && r.Body != http.NoBody
		if hasBody {
			if r.ProtoMajor == 1 {
				// Do not reuse the HTTP/1 connection or wait to finish its
				// request body, including net/http's post-handler cleanup.
				w.Header().Set("Connection", "close")
				_ = controller.SetReadDeadline(time.Now())
			}
			_ = controller.SetWriteDeadline(time.Now().Add(2 * time.Second))
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			core.WriteError(w, core.Fail("method_not_allowed", "The host wake stream requires GET.", http.StatusMethodNotAllowed))
			return
		}
		if hasBody {
			core.WriteError(w, core.Fail("invalid_request", "The host wake stream does not accept a request body.", http.StatusBadRequest))
			return
		}
		stoppedBeforeStart := func() bool {
			if requestCtx.Err() != nil {
				return true // There is no client to receive an error.
			}
			if shutdown.Err() == nil {
				return false
			}
			_ = controller.SetWriteDeadline(time.Now().Add(2 * time.Second))
			core.WriteError(w, core.Fail("stream_unavailable", "The host wake stream cannot start during shutdown.", http.StatusServiceUnavailable))
			return true
		}
		ctx, cancel := context.WithCancel(requestCtx)
		stop := context.AfterFunc(shutdown, cancel)
		defer func() { stop(); cancel() }()
		if shutdown.Err() != nil {
			cancel()
		}
		r = r.WithContext(ctx)
		authCtx, authCancel := context.WithTimeout(ctx, 2*time.Second)
		scope, err := apiroutes.Authorize(store, r.WithContext(authCtx))
		authCancel()
		if err != nil {
			if ctx.Err() != nil && stoppedBeforeStart() {
				return
			}
			core.WriteError(w, err)
			return
		}
		q, err := core.QueryKeys(r, "invalid_query", "host", "cursor", "limit")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		limit, err := core.PageLimit(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if stoppedBeforeStart() {
			return
		}
		if err = controller.SetWriteDeadline(time.Time{}); err != nil {
			core.WriteError(w, core.Fail("stream_unavailable", "This transport cannot provide bounded streaming writes.", 503))
			return
		}
		if stoppedBeforeStart() {
			return
		}
		started, failed := false, false
		defer func() {
			if started {
				// Idle waits have no deadline. At exit, bound the final
				// transport flush that happens after the handler returns.
				_ = controller.SetWriteDeadline(time.Now().Add(2 * time.Second))
			}
		}()
		send := func(frame []byte) error {
			if err := shutdown.Err(); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if len(frame) > (1 << 20) {
				return core.Fail("stream_frame_too_large", "The wake frame exceeds the stream frame bound.", 503)
			}
			if err := controller.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
				failed = true
				return err
			}
			if !started {
				if err := shutdown.Err(); err != nil {
					return err
				}
				if err := requestCtx.Err(); err != nil {
					return err
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("X-Accel-Buffering", "no")
				w.Header().Set("X-Request-ID", core.NewID("request"))
				w.WriteHeader(200)
				started = true
			}
			n, err := w.Write(frame)
			if err == nil && n != len(frame) {
				err = io.ErrShortWrite
			}
			if err == nil {
				err = controller.Flush()
			}
			clear := controller.SetWriteDeadline(time.Time{})
			if err == nil {
				err = clear
			}
			failed = err != nil
			return err
		}
		err = StreamHostWakeAttention(ctx, store, scope, q.Get("host"), q.Get("cursor"), limit,
			func(cursor string, data []byte) error {
				return send([]byte("event: host-wake\nid: " + cursor + "\ndata: " + string(data) + "\n\n"))
			},
			func() error { return send([]byte(": keepalive\n\n")) })
		if !started {
			// A connected caller must get a startup response, not an
			// implicit HTTP 200. Silent cancellation is for an already
			// started stream or a disconnected request only.
			if stoppedBeforeStart() {
				return
			}
			if err == nil {
				err = core.Fail("stream_unavailable", "The host wake stream could not start.", http.StatusServiceUnavailable)
			}
			_ = controller.SetWriteDeadline(time.Now().Add(2 * time.Second))
			core.WriteError(w, err)
			return
		}
		if err == nil || ctx.Err() != nil || shutdown.Err() != nil || failed {
			return
		}
		fault := &core.Error{Code: "stream_failed", Message: "The host wake stream could not continue."}
		var known *core.Error
		if errors.As(err, &known) {
			fault = &core.Error{Code: known.Code, Message: known.Message}
		}
		data, _ := json.Marshal(struct {
			Error     *core.Error `json:"error"`
			RequestID string      `json:"request_id"`
		}{fault, w.Header().Get("X-Request-ID")})
		_ = send([]byte("event: error\ndata: " + string(data) + "\n\n"))
	})
}
