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

// A tiny JSON request exercises the server writer hook without relying on
// throughput, request compression, or pressure on the test server.
func TestReadJSONLimitPreservesHTTPKeepAliveContractWithCompressedResponse(t *testing.T) {
	server := httptest.NewServer(CompressJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := ReadJSONLimit(w, r, &struct{}{}, 2); err != nil {
			WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusOK, struct{}{})
	})))
	defer server.Close()
	for _, tc := range []struct {
		body   string
		status int
		close  bool
	}{{"{}", http.StatusOK, false}, {"{} ", http.StatusBadRequest, true}} {
		req, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, copyErr := io.Copy(io.Discard, resp.Body)
		closeErr := resp.Body.Close()
		if copyErr != nil || closeErr != nil || resp.StatusCode != tc.status || resp.Close != tc.close ||
			resp.Header.Get("Content-Encoding") != "gzip" {
			t.Fatalf("HTTP response status=%d close=%v encoding=%q read=%v close body=%v", resp.StatusCode, resp.Close, resp.Header.Get("Content-Encoding"), copyErr, closeErr)
		}
	}
}
