package core

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func validIdempotencyKey(value string) bool {
	return value != "" && len(value) <= 128 && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\r\n\x00") && utf8.ValidString(value)
}

// IdempotencyKey admits one bounded key without normalizing its identity.
// Callers select the error code owned by their route contract.
func IdempotencyKey(r *http.Request, code string) (string, error) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) != 1 || !validIdempotencyKey(values[0]) {
		return "", Fail(code, "Use one valid nonempty Idempotency-Key of at most 128 bytes without surrounding whitespace.", http.StatusBadRequest)
	}
	return values[0], nil
}

// QueryKeys rejects malformed encoding and unsupported or repeated fields.
// Value validation and route-specific size bounds remain with the caller.
func QueryKeys(r *http.Request, code string, allowed ...string) (url.Values, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, Fail(code, "Use valid URL query encoding.", http.StatusBadRequest)
	}
	for name, values := range query {
		known := false
		for _, candidate := range allowed {
			if name == candidate {
				known = true
				break
			}
		}
		if !known || len(values) != 1 {
			return nil, Fail(code, "Use supported query fields once each.", http.StatusBadRequest)
		}
	}
	return query, nil
}

// AllowUploadTime gives authenticated uploads 30 seconds to arrive and
// leaves time to return a receipt or timeout after the body read. Never
// set a read deadline on a bodyless request (the disconnect watch is active).
func AllowUploadTime(w http.ResponseWriter, r *http.Request) {
	if r.Body == nil || r.Body == http.NoBody {
		return
	}
	control := http.NewResponseController(w)
	until := time.Now().Add(30 * time.Second)
	_ = control.SetReadDeadline(until)
	_ = control.SetWriteDeadline(until.Add(10 * time.Second))
}

func ReadJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	return ReadJSONLimit(w, r, dst, 256<<10)
}

// ReadJSONLimit preserves strict decoding while allowing a route's explicitly
// bounded combined fields to fit after ordinary JSON escaping.
func ReadJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	return readJSONLimit(w, r, dst, limit, false)
}

// ReadJSONLimitWithTimeout is the diagnostic-route variant that distinguishes
// a request body read timeout from invalid JSON without exposing its cause.
func ReadJSONLimitWithTimeout(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	return readJSONLimit(w, r, dst, limit, true)
}

type requestBodyTimeout struct {
	failure *Error
	cause   error
}

func (e requestBodyTimeout) Error() string   { return e.failure.Error() }
func (e requestBodyTimeout) Unwrap() []error { return []error{e.failure, e.cause} }

func readJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64, distinguishTimeout bool) error {
	r.Body = http.MaxBytesReader(BodyLimitResponseWriter(w), r.Body, limit)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var timeout net.Error
		if distinguishTimeout && errors.As(err, &timeout) && timeout.Timeout() {
			return requestBodyTimeout{
				failure: &Error{
					Code: "request_timeout", Message: "The request body did not arrive before the read deadline.", Status: http.StatusRequestTimeout,
				},
				cause: err,
			}
		}
		return Fail("validation_failed", fmt.Sprintf("The request body is unavailable or exceeds %d KiB.", limit>>10), 400)
	}
	if strictjson.Decode(data, dst) != nil {
		return Fail("validation_failed", "Use one strict JSON object with declared fields, unique keys and valid Unicode.", 400)
	}
	return nil
}

// BodyLimitResponseWriter preserves MaxBytesReader's native server notification:
// it checks the writer itself, not Unwrap. Only our compression wrapper and
// explicitly opted-in response wrappers are traversed; output still uses the
// original response writer.
func BodyLimitResponseWriter(w http.ResponseWriter) http.ResponseWriter {
	switch wrapped := w.(type) {
	case *jsonGzipWriter:
		return BodyLimitResponseWriter(wrapped.Unwrap())
	case interface{ BodyLimitResponseWriter() http.ResponseWriter }:
		return wrapped.BodyLimitResponseWriter()
	default:
		return w
	}
}
