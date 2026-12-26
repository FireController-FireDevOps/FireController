package main

import (
	"net"
	"net/http"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Body limits on the proxy listener. Each handler has its own, usually lower,
// limit; these stop a large body before any handler reads it.
const (
	proxyBodyBytes        = 256 << 10
	proxyMCPBodyBytes     = 2064 << 10
	proxyWebhookBodyBytes = 26 << 20
)

// limitProxyBodies applies the limits to requests that arrived on the proxy
// listener. Loopback callers keep only the handlers' own limits.
func limitProxyBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok && local.IP.IsLoopback() {
			next.ServeHTTP(w, r)
			return
		}
		limit := int64(proxyBodyBytes)
		switch r.URL.Path {
		case "/mcp":
			limit = proxyMCPBodyBytes
		case "/api/v1/hooks/github":
			limit = proxyWebhookBodyBytes
		}
		if r.ContentLength > limit {
			w.Header().Set("Connection", "close")
			http.Error(w, "Request body too large.", http.StatusRequestEntityTooLarge)
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = http.MaxBytesReader(core.BodyLimitResponseWriter(w), r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// validProxyListen accepts one address of this machine or all of them. The
// name is never resolved, and loopback already has --listen.
func validProxyListen(address string) bool {
	host, port, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	return err == nil && ip != nil && !ip.IsLoopback() && validPort(port)
}

func validPort(port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && n >= 0 && n <= 65535
}
