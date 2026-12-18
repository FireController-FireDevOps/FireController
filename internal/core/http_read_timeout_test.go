package core

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

type diagnosticTimeoutReader struct{ err error }

func (r diagnosticTimeoutReader) Read([]byte) (int, error) { return 0, r.err }

func TestReadJSONLimitWithTimeout(t *testing.T) {
	privateCause := fmt.Errorf("private transport detail: %w", os.ErrDeadlineExceeded)
	for _, tc := range []struct {
		name        string
		body        io.Reader
		distinguish bool
		status      int
		code        string
		cause       error
	}{
		{"deadline", diagnosticTimeoutReader{privateCause}, true, http.StatusRequestTimeout, "request_timeout", os.ErrDeadlineExceeded},
		{"legacy deadline", diagnosticTimeoutReader{privateCause}, false, http.StatusBadRequest, "validation_failed", nil},
		{"malformed", strings.NewReader(`{"value":`), true, http.StatusBadRequest, "validation_failed", nil},
		{"oversized", strings.NewReader(`{"value":1234567890}`), true, http.StatusBadRequest, "validation_failed", nil},
		{"strict duplicate", strings.NewReader(`{"value":1,"value":2}`), true, http.StatusBadRequest, "validation_failed", nil},
		{"valid", strings.NewReader(`{"value":1}`), true, 0, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", tc.body)
			res := httptest.NewRecorder()
			limit := int64(18)
			if tc.name == "strict duplicate" {
				limit = 4096
			}
			var input struct {
				Value int `json:"value"`
			}
			read := ReadJSONLimit
			if tc.distinguish {
				read = ReadJSONLimitWithTimeout
			}
			err := read(res, req, &input, limit)
			if tc.status == 0 {
				if err != nil || input.Value != 1 {
					t.Fatalf("input=%+v; err=%v", input, err)
				}
				return
			}
			if err == nil || tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Fatalf("missing expected error or cause: %v", err)
			}
			WriteError(res, err)
			body := res.Body.String()
			if res.Code != tc.status || !strings.Contains(body, `"code":"`+tc.code+`"`) || strings.Contains(body, "private transport detail") {
				t.Fatalf("response = %d %s", res.Code, body)
			}
		})
	}
}
