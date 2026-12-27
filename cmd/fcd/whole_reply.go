package main

import (
	"net/http"
	"strconv"
	"sync"
	"time"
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
func (w *wholeReply) Header() http.Header         { return w.header }

func (w *wholeReply) WriteHeader(status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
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
	if w.timer == nil {
		w.timer = time.AfterFunc(wholeReplyWait, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if !w.ended && !w.streaming && w.stream() == nil {
				_ = http.NewResponseController(w.ResponseWriter).Flush()
			}
		})
	}
	return nil
}

// stream sends what was kept; later writes go straight through.
func (w *wholeReply) stream() error {
	w.streaming = true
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

func (w *wholeReply) end(finished bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended {
		return
	}
	if finished && !w.streaming {
		w.start(http.StatusOK)
		// Explicit Content-Length (even empty) or committed Transfer-Encoding
		// leaves native framing in control.
		if _, hasLength := w.sent["Content-Length"]; len(w.data) > 0 && !hasLength && w.sent.Get("Transfer-Encoding") == "" {
			w.sent.Set("Content-Length", strconv.Itoa(len(w.data)))
		}
		_ = w.send()
	}
	w.ended = true
	if w.timer != nil {
		w.timer.Stop()
	}
}
