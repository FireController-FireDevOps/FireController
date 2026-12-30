package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--data-dir", t.TempDir(), "--proxy-listen", ":8080"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "--proxy-listen") {
		t.Fatal(code, stderr.String())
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
	}{
		{"/api/v1/projects", proxyBodyBytes},
		{"/api/v1/projects/p/jobs/j/files", 2052 << 10},
		{"/api/v1/projects/p/jobs/j/files/f", proxyBodyBytes},
		{"/api/v1/projects/p/jobs/j", proxyBodyBytes},
		{"/api/v1/projects/p/other/j/files", proxyBodyBytes},
		{"/mcp", proxyMCPBodyBytes},
		{"/api/v1/hooks/github", proxyWebhookBodyBytes},
	} {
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

func TestProxyListenerServesBesideLoopback(t *testing.T) {
	outside := ""
	addresses, _ := net.InterfaceAddrs()
	for _, address := range addresses {
		if ip, ok := address.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLoopback() {
			outside = ip.IP.String()
			break
		}
	}
	if outside == "" {
		t.Skip("this machine has only loopback")
	}
	free, err := net.Listen("tcp", net.JoinHostPort(outside, "0"))
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	free.Close()
	ctx, cancel := context.WithCancel(t.Context())
	stdout, stderr := &output{ready: make(chan struct{})}, &output{ready: make(chan struct{})}
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"--data-dir", t.TempDir() + "/private", "--listen", "127.0.0.1:0", "--proxy-listen", address}, stdout, stderr)
	}()
	select {
	case <-stdout.ready:
	case <-time.After(15 * time.Second):
		cancel()
		t.Fatal("not started", stderr.String())
	}
	response, err := http.Get("http://" + address + "/readyz")
	if err != nil || response.StatusCode != 200 {
		t.Error(response, err)
	} else {
		response.Body.Close()
	}
	http.DefaultClient.CloseIdleConnections()
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatal(code, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("did not stop")
	}
}

func TestProxyUploadRefusal(t *testing.T) {
	const path = "/api/v1/projects/p/jobs/j/files"
	handler := limitProxyBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("oversized body reached the handler")
	}))
	for _, method := range []string{"POST", "PATCH"} {
		r := httptest.NewRequest(method, path, nil)
		r.ContentLength = proxyBodyBytes + 1
		if method == "POST" {
			r.ContentLength = (2052 << 10) + 1
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusRequestEntityTooLarge || method == "POST" && !strings.Contains(w.Body.String(), `"code":"request_too_large"`) {
			t.Fatalf("%s got %d %s", method, w.Code, w.Body)
		}
	}
}
