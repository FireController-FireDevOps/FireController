package main

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// wholeReplyWait is how long the start of a reply waits for its end, and
// wholeReplyBytes how much of it is kept meanwhile. Past either it streams.
const (
	wholeReplyWait  = 20 * time.Millisecond
	wholeReplyBytes = 1 << 20
)

// wholeReplies sends a quick reply to a request with a body in one piece.
// A Go proxy such as Traefik may still be finishing with the request body when
// the reply starts, and then closes the connection (golang.org/issue/40747).
// A reply that arrives in two parts loses its end that way.
func wholeReplies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		reply := &wholeReply{ResponseWriter: w, header: http.Header{}}
		// After a panic nothing may be sent, nor the writer used, by the timer.
		defer reply.end(false)
		next.ServeHTTP(reply, r)
		reply.end(true)
	})
}

type wholeReply struct {
	http.ResponseWriter
	header http.Header // the handler's, which the timer never reads

	mu        sync.Mutex
	timer     *time.Timer
	sent      http.Header // as it was when the handler chose the status
	status    int
	data      []byte
	streaming bool
	ended     bool
}

func (w *wholeReply) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// BodyLimitResponseWriter forwards only the body limiter's native server hook.
func (w *wholeReply) BodyLimitResponseWriter() http.ResponseWriter {
	return core.BodyLimitResponseWriter(w.ResponseWriter)
}
func (w *wholeReply) Header() http.Header { return w.header }

func (w *wholeReply) WriteHeader(status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// net/http sends informational responses immediately without selecting
	// the final status. Its 101 response is final, not informational.
	if !w.ended && w.status == 0 && status >= 100 && status <= 199 && status != http.StatusSwitchingProtocols {
		header := w.ResponseWriter.Header()
		previous := header.Clone()
		maps.Copy(header, w.header)
		w.ResponseWriter.WriteHeader(status)
		// The handler can remove or change interim headers before its final
		// reply. Keep its own map authoritative for that later snapshot.
		clear(header)
		maps.Copy(header, previous)
		return
	}
	w.start(status)
}

func (w *wholeReply) start(status int) {
	if w.status == 0 && !w.ended {
		w.status, w.sent = status, w.header.Clone()
	}
}

func (w *wholeReply) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended {
		return 0, http.ErrHandlerTimeout
	}
	w.start(http.StatusOK)
	if !w.streaming {
		// net/http refuses nonempty bodies for these final statuses, before
		// checking Content-Length. HEAD still accepts writes; the native
		// writer suppresses the actual body.
		if len(data) > 0 && (w.status >= 100 && w.status <= 199 ||
			w.status == http.StatusNoContent || w.status == http.StatusNotModified) {
			return 0, http.ErrBodyNotAllowed
		}
		// Use the committed header, not the handler's live map. If a write
		// would exceed a valid declared length, hand off the accepted prefix
		// first and let net/http refuse this write. That also preserves its
		// accounting and errors on every subsequent write.
		length, err := strconv.ParseInt(w.sent.Get("Content-Length"), 10, 64)
		overLength := err == nil && length >= 0 && int64(len(data)) > length-int64(len(w.data))
		if overLength || len(data) > wholeReplyBytes-len(w.data) {
			if err := w.stream(); err != nil {
				return 0, err
			}
		}
	}
	if w.streaming {
		return w.ResponseWriter.Write(data)
	}
	w.data = append(w.data, data...)
	w.startTimer()
	return len(data), nil
}

func (w *wholeReply) Flush() { _ = w.FlushError() }

func (w *wholeReply) FlushError() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended {
		return http.ErrHandlerTimeout
	}
	w.start(http.StatusOK)
	if w.streaming {
		return http.NewResponseController(w.ResponseWriter).Flush()
	}
	w.startTimer()
	return nil
}

// startTimer is called with mu held, on the first buffered write or flush.
func (w *wholeReply) startTimer() {
	if w.timer == nil {
		w.timer = time.AfterFunc(wholeReplyWait, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if !w.ended && !w.streaming && w.stream() == nil {
				_ = http.NewResponseController(w.ResponseWriter).Flush()
			}
		})
	}
}

// stream sends what was kept; later writes go straight through.
func (w *wholeReply) stream() error {
	w.streaming = true
	// An explicitly blank transfer coding has the same automatic-framing
	// meaning as no coding. On a flush, however, net/http emits both the
	// blank value and its own chunked coding. Do not emit that invalid pair;
	// leave all nonempty declarations and buffered handoffs untouched.
	if values := w.sent["Transfer-Encoding"]; len(values) == 1 && values[0] == "" {
		w.sent["Transfer-Encoding"] = nil
	}
	return w.send()
}

func (w *wholeReply) send() error {
	header := w.ResponseWriter.Header()
	for name, values := range w.sent {
		header[name] = values
	}
	w.ResponseWriter.WriteHeader(w.status)
	data := w.data
	w.data = nil
	if len(data) == 0 {
		return nil
	}
	_, err := w.ResponseWriter.Write(data)
	return err
}

// prepareBufferedTrailers runs only after the handler returns, under mu.
// A late TrailerPrefix key still has to be visible when net/http chooses
// framing. The timer cannot read the live handler header map.
func (w *wholeReply) prepareBufferedTrailers() bool {
	hasTrailers := len(w.sent.Values("Trailer")) != 0
	for name := range w.sent {
		if strings.HasPrefix(name, http.TrailerPrefix) {
			hasTrailers = true
		}
	}
	for name := range w.header {
		if strings.HasPrefix(name, http.TrailerPrefix) {
			hasTrailers = true
			if _, ok := w.sent[name]; !ok {
				w.sent[name] = nil
			}
		}
	}
	return hasTrailers
}

// copyTrailers publishes only final trailer values, after the initial
// header/body handoff but before returning from ServeHTTP. Ordinary
// headers remain frozen; net/http handles validity and wire framing.
func (w *wholeReply) copyTrailers() {
	header := w.ResponseWriter.Header()
	copyValue := func(name string) {
		if values, ok := w.header[name]; ok {
			header[name] = slices.Clone(values)
		} else {
			delete(header, name)
		}
	}
	for _, declaration := range w.sent.Values("Trailer") {
		for _, field := range strings.Split(declaration, ",") {
			if name := http.CanonicalHeaderKey(strings.TrimSpace(field)); name != "" {
				copyValue(name)
			}
		}
	}
	for name := range w.sent {
		if strings.HasPrefix(name, http.TrailerPrefix) {
			copyValue(name)
		}
	}
	for name := range w.header {
		if strings.HasPrefix(name, http.TrailerPrefix) {
			copyValue(name)
		}
	}
}

func (w *wholeReply) end(finished bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended {
		return
	}
	if finished {
		if !w.streaming {
			w.start(http.StatusOK)
			hasTrailers := w.prepareBufferedTrailers()
			// Like net/http, honor an explicit nil or empty header as an
			// opt-out of automatic Content-Length. A committed nonempty
			// Transfer-Encoding also leaves the native framing in control.
			if _, hasLength := w.sent["Content-Length"]; !hasTrailers && len(w.data) > 0 && !hasLength && w.sent.Get("Transfer-Encoding") == "" {
				w.sent.Set("Content-Length", strconv.Itoa(len(w.data)))
			}
			_ = w.send()
		}
		w.copyTrailers()
	}
	w.ended = true
	if w.timer != nil {
		w.timer.Stop()
	}
}
