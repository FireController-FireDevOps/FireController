package mcpadapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	remoteBodyBytes    = client.ReviewBatchMaxBytes + 16<<10
	remoteRequests     = 32
	remoteWaits        = 8
	remotePagePictures = 8
	remoteActionsReads = 2
	// Leave room before the host ends a request at 120 seconds.
	remoteLifetime    = 110 * time.Second
	remoteAuthBudget  = 2 * time.Second
	remoteWriteBudget = 10 * time.Second
)

var remoteProtocolVersions = []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26"}

// RemoteConfig selects the externally visible HTTPS origin and any accepted
// Origin header values. The zero value leaves remote MCP disabled.
type RemoteConfig struct {
	PagePictures   bool
	Origin         string
	AllowedOrigins []string
}

func (c RemoteConfig) Validate() error {
	invalid := errors.New("Use an HTTPS origin without a path, query or fragment and at most eight explicit allowed origins.")
	if c.Origin == "" && len(c.AllowedOrigins) == 0 {
		return nil
	}
	if !validHTTPSOrigin(c.Origin) || len(c.AllowedOrigins) > 8 {
		return invalid
	}
	if explicitDefaultHTTPSPort(c.Origin) {
		return errors.New("Omit the default HTTPS port (:443) from the canonical origin.")
	}
	if want := canonicalHTTPSOriginSpelling(c.Origin); want != c.Origin {
		return fmt.Errorf("Use the canonical HTTPS origin spelling %q.", want)
	}
	for _, origin := range c.AllowedOrigins {
		if !validHTTPSOrigin(origin) {
			return invalid
		}
		if explicitDefaultHTTPSPort(origin) {
			return errors.New("Omit the default HTTPS port (:443) from allowed origins.")
		}
		if want := canonicalHTTPSOriginSpelling(origin); want != origin {
			return fmt.Errorf("Use the canonical HTTPS allowed-origin spelling %q.", want)
		}
	}
	return nil
}

// explicitDefaultHTTPSPort receives an origin already parsed by validHTTPSOrigin.
func explicitDefaultHTTPSPort(origin string) bool {
	u, _ := url.Parse(origin)
	port, _ := strconv.ParseUint(u.Port(), 10, 16)
	return port == 443
}

// canonicalHTTPSOriginSpelling receives a validated origin with no explicit
// default port. Match browser host case and decimal service-port spelling,
// without rewriting the configured Origin used by the exact request check.
func canonicalHTTPSOriginSpelling(origin string) string {
	u, _ := url.Parse(origin)
	host := strings.ToLower(u.Hostname())
	if strings.HasPrefix(u.Host, "[") {
		ip, _ := netip.ParseAddr(host)
		host = ip.String()
		if ip.Is4In6() {
			// WHATWG uses hexadecimal IPv6 pieces even for mapped IPv4.
			bytes := ip.As16()
			host = fmt.Sprintf("::ffff:%x:%x", uint16(bytes[12])<<8|uint16(bytes[13]), uint16(bytes[14])<<8|uint16(bytes[15]))
		}
		host = "[" + host + "]"
	} else {
		host, _ = canonicalUnbracketedHTTPSHost(host)
	}
	if port := u.Port(); port != "" {
		value, _ := strconv.ParseUint(port, 10, 16)
		host += ":" + strconv.FormatUint(value, 10)
	}
	return "https://" + host
}

// canonicalUnbracketedHTTPSHost requires domains in their browser-serialized
// ASCII form (A-labels for internationalized names). Numeric hosts use exact
// dotted decimal, not the alternate spellings accepted by a URL parser.
func canonicalUnbracketedHTTPSHost(host string) (string, bool) {
	for _, r := range host {
		if r >= 128 {
			return "", false
		}
	}
	trimmed := strings.TrimSuffix(host, ".")
	last := trimmed[strings.LastIndexByte(trimmed, '.')+1:]
	if last == "" {
		return "", false
	}
	decimal := strings.Trim(last, "0123456789") == ""
	hexadecimal := strings.HasPrefix(last, "0x") &&
		strings.Trim(last[2:], "0123456789abcdef") == ""
	if !decimal && !hexadecimal {
		return host, true
	}
	ip, err := netip.ParseAddr(trimmed)
	if err != nil || !ip.Is4() {
		return "", false
	}
	return ip.String(), true
}

func validHTTPSOrigin(origin string) bool {
	if len(origin) > 512 || !strings.HasPrefix(origin, "https://") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host {
		return false
	}
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(u.Hostname())
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return false
		}
	} else if _, ok := canonicalUnbracketedHTTPSHost(strings.ToLower(u.Hostname())); !ok {
		return false
	}
	if port := u.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		return err == nil && value != 0
	}
	return !strings.HasSuffix(u.Host, ":")
}

type connectorRequestKey struct{}

type connectorRequest struct {
	identity profile.Context
	binding  core.ConnectorBinding
	access   core.ConnectorAccess
	token    string
	lifetime context.Context
}

type remoteMCP struct {
	pagePictures     bool
	store            *core.Store
	destination      string
	pool             *client.TransportPool
	waits            chan struct{}
	pagePictureSlots chan struct{}
	actionsReads     chan struct{}
	events           *eventDispatcher
}

// NewRemoteHandler exposes the same typed tool dispatch as stdio through an
// authenticated stateless SDK server. Use the daemon's bound loopback address.
func NewRemoteHandler(lifetime context.Context, store *core.Store, c RemoteConfig, address string) (http.Handler, func(), error) {
	if err := c.Validate(); err != nil {
		return nil, nil, err
	}
	host, port, err := net.SplitHostPort(address)
	if c.Origin == "" || err != nil || !net.ParseIP(host).IsLoopback() || port == "" || port == "0" {
		return nil, nil, errors.New("Remote MCP requires an explicit origin and a bound loopback listener.")
	}
	publicHost := strings.TrimPrefix(c.Origin, "https://")
	allowedOrigins := append([]string{c.Origin}, c.AllowedOrigins...)
	remote := &remoteMCP{
		pagePictures: c.PagePictures, store: store, destination: "http://" + address,
		pool: client.NewTransportPool(), waits: make(chan struct{}, remoteWaits),
		pagePictureSlots: make(chan struct{}, remotePagePictures),
		actionsReads:     make(chan struct{}, remoteActionsReads),
		events:           newEventDispatcher(lifetime, store),
	}
	remote.events.start()
	// Remote catalogs always offer as_worker: hosted clients such as ChatGPT
	// cache a connector's tool schemas, so a grant later widened to several
	// workers must not depend on rediscovery. It is required only when the
	// selected project's binding has several workers.
	single := connectorToolServer(profile.Binding{}, remote, false, true)
	multiServer := connectorToolServer(profile.Binding{}, remote, true, true)
	streamable := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		if request, ok := r.Context().Value(connectorRequestKey{}).(*connectorRequest); ok && request.access.MultiProject {
			return multiServer
		}
		return single
	}, &mcp.StreamableHTTPOptions{
		Stateless: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		// The wrapper checks the explicitly configured public Host and Origin.
		DisableLocalhostProtection: true, MaxRequestBodyBytes: remoteBodyBytes,
		PropagateRequestCancellation: true,
	})
	requests := make(chan struct{}, remoteRequests)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !strings.EqualFold(r.Host, publicHost) {
			core.WriteError(w, core.Fail("forbidden", "The requested MCP host is unavailable.", http.StatusForbidden))
			return
		}
		origins := r.Header.Values("Origin")
		if len(origins) > 1 || len(origins) == 1 && !slices.Contains(allowedOrigins, origins[0]) {
			core.WriteError(w, core.Fail("forbidden", "The MCP origin is not allowed.", http.StatusForbidden))
			return
		}
		for name := range r.Header {
			if strings.HasPrefix(strings.ToLower(name), "x-fc-") {
				core.WriteError(w, core.Fail("validation_failed", "The MCP connection does not accept FireController identity headers.", http.StatusBadRequest))
				return
			}
		}
		select {
		case requests <- struct{}{}:
			defer func() { <-requests }()
		default:
			core.WriteError(w, core.Fail("overloaded", "Remote MCP request capacity is occupied.", http.StatusTooManyRequests))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), remoteLifetime)
		defer cancel()
		stop := context.AfterFunc(lifetime, cancel)
		defer stop()
		authCtx, cancelAuth := context.WithTimeout(ctx, remoteAuthBudget)
		access, token, err := store.AuthenticateConnector(r.WithContext(authCtx))
		cancelAuth()
		if err == nil && (len(access.Bindings) == 0 || !access.MultiProject && len(access.Bindings) != 1) {
			err = core.Fail("unauthorized", "A valid connector credential is required.", http.StatusUnauthorized)
		}
		if err != nil {
			var failure *core.Error
			if errors.As(err, &failure) && failure.Status == http.StatusUnauthorized {
				// OAuth clients discover the authorization server from here.
				w.Header().Set("WWW-Authenticate", `Bearer realm="FireController MCP", resource_metadata="`+c.Origin+`/.well-known/oauth-protected-resource/mcp"`)
			}
			core.WriteError(w, err)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			core.WriteError(w, core.Fail("method_not_allowed", "Use POST for stateless MCP.", http.StatusMethodNotAllowed))
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Mcp-Session-Id")) != 0 {
			core.WriteError(w, core.Fail("validation_failed", "Use the MCP resource URL without a query or session selector.", http.StatusBadRequest))
			return
		}
		versions := r.Header.Values("Mcp-Protocol-Version")
		if len(versions) > 1 || len(versions) == 1 && versions[0] == "" {
			core.WriteError(w, core.Fail("validation_failed", "Select a supported MCP protocol version.", http.StatusBadRequest))
			return
		}
		method, body, ok := readRemoteEnvelope(w, r, r.Header.Get("Mcp-Protocol-Version"))
		if !ok || !validateRemotePOSTMedia(w, r.Header) {
			return
		}
		controller := http.NewResponseController(w)
		// The host's ordinary absolute deadline must not cover the tool wait.
		// Every actual response write instead gets a separate short budget.
		if err := controller.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return
		}
		deadline, _ := ctx.Deadline()
		w = privateRemoteResponse{w, deadline}
		if strings.HasPrefix(method, "events/") {
			remote.events.serveEvents(w, ctx, method, body, token, access.ExpectedIdentity(), r.Header.Get("Mcp-Protocol-Version"))
			return
		}
		request := &connectorRequest{
			identity: profile.Context{Profile: "connector", ServerURL: c.Origin, InstanceID: store.InstanceID()},
			access:   access, token: token, lifetime: ctx,
		}
		if !access.MultiProject {
			request.binding = access.Bindings[0]
			request.identity.ProjectID = request.binding.ProjectID
			request.identity.WorkerID = request.binding.WorkerID
		}
		r = r.Clone(context.WithValue(ctx, connectorRequestKey{}, request))
		r.Header.Del("Authorization")
		if method == "initialize" || method == "server/discover" {
			capture := &capabilityWriter{header: http.Header{}}
			streamable.ServeHTTP(privateRemoteResponse{capture, deadline}, r)
			capture.finish(w)
			return
		}
		streamable.ServeHTTP(w, r)
	})
	return handler, func() {
		remote.events.close()
		remote.pool.Close()
	}, nil
}

// The SDK sets cache directives for event streams. Preserve no-store for
// both its protocol responses and streams carrying private tool results.
type privateRemoteResponse struct {
	http.ResponseWriter
	deadline time.Time
}

func (w privateRemoteResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w privateRemoteResponse) startWrite() error {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	deadline := time.Now().Add(remoteWriteBudget)
	if w.deadline.Before(deadline) {
		deadline = w.deadline
	}
	err := http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

func (w privateRemoteResponse) WriteHeader(status int) {
	if w.startWrite() == nil {
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w privateRemoteResponse) Write(data []byte) (int, error) {
	if err := w.startWrite(); err != nil {
		return 0, err
	}
	return w.ResponseWriter.Write(data)
}
func (w privateRemoteResponse) Flush() { _ = w.FlushError() }

func (w privateRemoteResponse) FlushError() error {
	if err := w.startWrite(); err != nil {
		return err
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func readRemoteEnvelope(w http.ResponseWriter, r *http.Request, version string) (string, []byte, bool) {
	limited := http.MaxBytesReader(w, r.Body, remoteBodyBytes)
	body, err := io.ReadAll(limited)
	_ = limited.Close()
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		core.WriteError(w, core.Fail("request_timeout", "The MCP request took too long to arrive. No tool ran.", http.StatusRequestTimeout))
		return "", nil, false
	}
	var sizeError *http.MaxBytesError
	if r.ContentLength > remoteBodyBytes || errors.As(err, &sizeError) {
		core.WriteError(w, core.Fail("request_too_large", "The MCP request exceeds 2064 KiB including JSON. No tool ran.", http.StatusRequestEntityTooLarge))
		return "", nil, false
	}
	trimmed := bytes.TrimSpace(body)
	// Single request admission prevents a legacy batch from multiplying the
	// work admitted by one HTTP slot.
	if err != nil || len(trimmed) == 0 || trimmed[0] != '{' || strictjson.Validate(body) != nil {
		core.WriteError(w, core.Fail("validation_failed", "Send one strict JSON-RPC object per POST.", http.StatusBadRequest))
		return "", nil, false
	}
	message, err := jsonrpc.DecodeMessage(body)
	request, ok := message.(*jsonrpc.Request)
	if err != nil || !ok {
		core.WriteError(w, core.Fail("validation_failed", "Send one JSON-RPC request or notification per POST.", http.StatusBadRequest))
		return "", nil, false
	}
	const unavailable = "The requested MCP method is unavailable."
	allowed := false
	switch request.Method {
	case "server/discover", "initialize", "notifications/initialized", "notifications/cancelled", "ping", "tools/list", "tools/call",
		"events/list", "events/subscribe", "events/unsubscribe":
		allowed = true
	}
	if version != "" && !slices.Contains(remoteProtocolVersions, version) {
		// Qualify only an authenticated, well-formed modern-style call for
		// negotiation before checking method availability. Neither an
		// untrusted version nor selector is echoed.
		parsed, dateErr := time.Parse(time.DateOnly, version)
		if dateErr == nil && parsed.Format(time.DateOnly) == version &&
			request.IsCall() && request.Method != "" && matchingMCPHeaders(r.Header, request) &&
			matchingDeclaredProtocolVersion(version, request.Params) {
			if !validateRemotePOSTMedia(w, r.Header) || writeRemoteEnvelopeErrorWithData(w, body, http.StatusBadRequest,
				-32022, "Unsupported MCP protocol version.", map[string]any{"supported": remoteProtocolVersions}) {
				return "", nil, false
			}
		}
		core.WriteError(w, core.Fail("validation_failed", "Select a supported MCP protocol version.", http.StatusBadRequest))
		return "", nil, false
	}
	modern := version == "2026-07-28"
	if !allowed && (!modern || !request.IsCall()) {
		core.WriteError(w, core.Fail("method_not_allowed", unavailable, http.StatusBadRequest))
		return "", nil, false
	}
	// The SDK's header mismatch text includes the supplied values. Check its
	// modern method and tool selectors here so the refusal stays generic.
	eventMethod := strings.HasPrefix(request.Method, "events/")
	versionMismatch := !eventMethod && version != "" &&
		conflictingProtocolVersion(version, request.Params)
	if ((eventMethod || !allowed) && !matchingEventProtocolVersion(version, request.Params)) ||
		(version == "2026-07-28" && !matchingMCPHeaders(r.Header, request)) || versionMismatch {
		const detail = "The MCP selectors must match the request."
		if (version == "2026-07-28" || versionMismatch) && request.IsCall() {
			if writeRemoteEnvelopeError(w, body, http.StatusBadRequest, -32020, detail) {
				return "", nil, false
			}
		}
		core.WriteError(w, core.Fail("validation_failed", detail, http.StatusBadRequest))
		return "", nil, false
	}
	if !allowed {
		if !writeRemoteEnvelopeError(w, body, http.StatusNotFound, -32601, unavailable) {
			core.WriteError(w, core.Fail("method_not_allowed", unavailable, http.StatusBadRequest))
		}
		return "", nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return request.Method, body, true
}

func writeRemoteEnvelopeError(w http.ResponseWriter, body []byte, status, code int, message string) bool {
	return writeRemoteEnvelopeErrorWithData(w, body, status, code, message, nil)
}

func writeRemoteEnvelopeErrorWithData(w http.ResponseWriter, body []byte, status, code int, message string, data map[string]any) bool {
	// Preserve the original JSON-RPC id's wire value.
	var envelope map[string]json.RawMessage
	if json.Unmarshal(body, &envelope) != nil || len(envelope["id"]) == 0 {
		return false
	}
	failure := map[string]any{"code": code, "message": message}
	if data != nil {
		failure["data"] = data
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      envelope["id"],
		"error":   failure,
	})
	return true
}

// Match the SDK's case-sensitive object keys, not encoding/json's struct
// field matching. Omitted metadata remains valid for legacy requests.
func remoteDeclaredProtocolVersion(raw json.RawMessage) (string, bool, error) {
	var params map[string]json.RawMessage
	if len(raw) == 0 {
		return "", false, nil
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return "", false, err
	}
	metadata, present := params["_meta"]
	if !present {
		return "", false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &fields); err != nil {
		return "", false, err
	}
	value, present := fields[mcp.MetaKeyProtocolVersion]
	if !present {
		return "", false, nil
	}
	var version string
	err := json.Unmarshal(value, &version)
	return version, true, err
}

func conflictingProtocolVersion(header string, raw json.RawMessage) bool {
	version, present, err := remoteDeclaredProtocolVersion(raw)
	return err != nil || present && version != header
}

func matchingDeclaredProtocolVersion(header string, raw json.RawMessage) bool {
	version, present, err := remoteDeclaredProtocolVersion(raw)
	return err == nil && present && version != "" && version == header
}

// Events are handled before the SDK, so mirror its modern protocol-envelope
// selection here instead of letting an older header choose the legacy path.
func matchingEventProtocolVersion(header string, raw json.RawMessage) bool {
	version, present, err := remoteDeclaredProtocolVersion(raw)
	return err == nil && (!present && header != "2026-07-28" ||
		present && version != "" && version == header)
}

// Events bypass the SDK dispatcher but use the same stateless HTTP media
// contract. Preserve the SDK's media-range, list and parameter handling.
func validateRemotePOSTMedia(w http.ResponseWriter, headers http.Header) bool {
	if mediaType, _, err := mime.ParseMediaType(headers.Get("Content-Type")); err != nil || mediaType != "application/json" {
		http.Error(w, "Content-Type must be 'application/json'", http.StatusUnsupportedMediaType)
		return false
	}
	var jsonOK, streamOK bool
	for _, value := range headers.Values("Accept") {
		for _, mediaRange := range strings.Split(value, ",") {
			base, _, _ := strings.Cut(mediaRange, ";")
			switch strings.ToLower(strings.TrimSpace(base)) {
			case "application/json", "application/*":
				jsonOK = true
			case "text/event-stream", "text/*":
				streamOK = true
			case "*/*":
				jsonOK, streamOK = true, true
			}
		}
	}
	if !jsonOK || !streamOK {
		http.Error(w, "Accept must contain both 'application/json' and 'text/event-stream'", http.StatusBadRequest)
		return false
	}
	return true
}

func matchingMCPHeaders(headers http.Header, request *jsonrpc.Request) bool {
	method := headers.Values("Mcp-Method")
	if len(method) != 1 || method[0] != request.Method {
		return false
	}
	switch request.Method {
	case "tools/call", "prompts/get", "resources/read":
	default:
		return true
	}
	// Match the SDK's exact field lookup before forwarding a selector.
	var params map[string]json.RawMessage
	names := headers.Values("Mcp-Name")
	if len(names) != 1 || names[0] == "" || json.Unmarshal(request.Params, &params) != nil {
		return false
	}
	field := "name"
	if request.Method == "resources/read" {
		field = "uri"
	}
	var expected string
	if json.Unmarshal(params[field], &expected) != nil || expected == "" {
		return false
	}
	name := names[0]
	if encoded, ok := strings.CutPrefix(name, "=?base64?"); ok && strings.HasSuffix(encoded, "?=") {
		decoded, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSuffix(encoded, "?="))
		if err != nil {
			return false
		}
		name = string(decoded)
	}
	return name != "" && name == expected
}

// connectorRecheckFailure classifies a failed access recheck. A recheck that
// could not finish (storage busy, deadline) withholds the result like a real
// access change, but says so: the caller should retry, not rebind.
func connectorRecheckFailure(err error, write bool) *Diagnostic {
	if errors.Is(err, core.ErrConnectorWorkerSelectionRequired) && !write {
		return diagnostic("invalid_arguments", "More than one worker is now eligible; the implicitly selected read result was withheld.", "Pass the exact as_worker for this chat and retry the read.")
	}
	var failure *core.Error
	if errors.As(err, &failure) && (failure.Code == "overloaded" || failure.Code == "storage_unavailable") {
		d := diagnostic("overloaded", "The connector's final access check could not finish in time, so the result was withheld. No access change was found.", "Retry the same call shortly.")
		if write {
			d.OutcomeUnknown = true
			d.Action += " Recover the original operation with its exact arguments and idempotency key."
		}
		return d
	}
	return connectorAccessChanged(write)
}

func connectorAccessChanged(write bool) *Diagnostic {
	d := diagnostic("connector_access_changed", "The connector could not verify current project access before delivering the result.", "Verify the original connector binding and its current access before retrying.")
	if write {
		d.OutcomeUnknown = true
		d.Action += " Recover the original operation with its exact arguments and idempotency key."
	}
	return d
}
