package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

func TestBodyLimitBindsUnderlyingCompressionWriter(t *testing.T) {
	base := httptest.NewRecorder()
	compressed := &jsonGzipWriter{ResponseWriter: base}
	if bodyLimitResponseWriter(compressed) != base {
		t.Fatal("body limit did not bind the underlying compression writer")
	}
	if bodyLimitResponseWriter(base) != base {
		t.Fatal("unchanged writer was replaced")
	}
}

func TestReadJSONLimitKeepsFragmentedBodyBoundary(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{{"{}", true}, {"{} ", false}} {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Body = io.NopCloser(iotest.OneByteReader(strings.NewReader(tc.body)))
		err := ReadJSONLimit(httptest.NewRecorder(), req, &struct{}{}, 2)
		if (err == nil) != tc.ok {
			t.Fatalf("body %q: error %v, expected success %t", tc.body, err, tc.ok)
		}
	}
}
