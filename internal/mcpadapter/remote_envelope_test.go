package mcpadapter

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

func TestRemoteEnvelopeRejectsIncompleteRequestsBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   io.Reader
		status int
		code   string
	}{
		{"timeout", iotest.ErrReader(context.DeadlineExceeded), http.StatusRequestTimeout, "request_timeout"},
		{"oversized", strings.NewReader(strings.Repeat("a", 2064*1024+1)), http.StatusRequestEntityTooLarge, "request_too_large"},
		{"interrupted", iotest.ErrReader(errors.New("read stopped")), http.StatusBadRequest, "validation_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", tc.body)
			req.ContentLength = -1
			w := httptest.NewRecorder()
			if method, body, ok := readRemoteEnvelope(w, req, "2025-11-25"); ok || method != "" || body != nil {
				t.Fatal("incomplete request reached dispatch")
			}
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || tc.status != http.StatusBadRequest && !strings.Contains(w.Body.String(), "No tool ran.") {
				t.Fatalf("unexpected response %d %s", w.Code, w.Body.String())
			}
		})
	}
}
