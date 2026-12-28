package main

import (
	"net"
	"net/http"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

// Body limits on the proxy listener. Each handler has its own, usually lower,
// limit; these stop a large body before any handler reads it.
const (
	proxyBodyBytes        = 256 << 10
	proxyMCPBodyBytes     = 2064 << 10
	proxyWebhookBodyBytes = 26 << 20
)

// Only the POST collection route accepts the file itself.
func jobFileUpload(r *http.Request) bool {
	path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/projects/")
	if r.Method != http.MethodPost || !ok {
		return false
	}
	parts := strings.SplitN(path, "/", 5)
	return len(parts) == 4 && parts[0] != "" && parts[1] == "jobs" && parts[2] != "" && parts[3] == "files"
}

// limitProxyBodies applies the limits to requests that arrived on the proxy
// listener. Loopback callers keep only the handlers' own limits.
func limitProxyBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok && local.IP.IsLoopback() {
			next.ServeHTTP(w, r)
			return
		}
		limit := int64(proxyBodyBytes)
		upload := jobFileUpload(r)
		switch {
		case upload:
			limit = jobs.FileUploadBodyBytes
		case r.URL.Path == "/mcp":
			limit = proxyMCPBodyBytes
		case r.URL.Path == "/api/v1/hooks/github":
			limit = proxyWebhookBodyBytes
		}
		if r.ContentLength > limit {
			w.Header().Set("Connection", "close")
			switch {
			case upload:
				core.WriteError(w, core.Fail("request_too_large", "The upload exceeds 2052 KiB including base64 and JSON. Nothing was added.", http.StatusRequestEntityTooLarge))
			case r.URL.Path == "/mcp":
				core.WriteError(w, core.Fail("request_too_large", "The MCP request exceeds 2064 KiB including JSON. No tool ran.", http.StatusRequestEntityTooLarge))
			default:
				http.Error(w, "Request body too large.", http.StatusRequestEntityTooLarge)
			}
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
