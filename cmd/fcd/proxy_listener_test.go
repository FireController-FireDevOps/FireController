package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxyListenNeedsAnExplicitOutsideAddress(t *testing.T) {
	for address, want := range map[string]bool{
		"0.0.0.0:8080": true, "10.42.0.7:8080": true, "[::]:8080": true,
		"": false, ":8080": false, "127.0.0.1:8080": false, "localhost:8080": false, "example.com:8080": false, "0.0.0.0": false, "0.0.0.0:http": false,
	} {
		if validProxyListen(address) != want {
			t.Error(address, !want)
		}
	}
}

func TestProxyListenerLimitsBodiesLoopbackDoesNot(t *testing.T) {
	handler := limitProxyBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	send := func(ip, path string, size int, chunked bool) int {
		t.Helper()
		r := httptest.NewRequest("POST", path, bytes.NewReader(make([]byte, size)))
		if chunked {
			r.ContentLength = -1
		}
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP(ip), Port: 8080}))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	const outside = "10.42.0.7"
	for _, tc := range []struct {
		path  string
		limit int
	}{{"/api/v1/projects", proxyBodyBytes}, {"/mcp", proxyMCPBodyBytes}, {"/api/v1/hooks/github", proxyWebhookBodyBytes}} {
		if got := send(outside, tc.path, tc.limit, false); got != 200 {
			t.Error(tc.path, "refused a body at its limit", got)
		}
		if got := send(outside, tc.path, tc.limit+1, false); got != http.StatusRequestEntityTooLarge {
			t.Error(tc.path, "accepted a declared body over its limit", got)
		}
		if got := send(outside, tc.path, tc.limit+1, true); got != http.StatusTeapot {
			t.Error(tc.path, "read past its limit without a declared length", got)
		}
		if got := send("127.0.0.1", tc.path, tc.limit+1, false); got != 200 {
			t.Error(tc.path, "limited a loopback caller", got)
		}
	}
}
