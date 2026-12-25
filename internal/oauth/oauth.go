// Package oauth serves the OAuth 2.1 authorization server that lets remote MCP
// clients connect with the operator's browser sign-in instead of a pasted
// connector token. Metadata follows RFC 8414 and RFC 9728, clients register
// with RFC 7591, codes require PKCE S256 and redirects carry RFC 9207 iss.
// Consent mints an ordinary worker-bound connector credential (see core).
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	codeTTL          = 5 * time.Minute
	codeLimit        = core.OAuthPendingCodeLimit
	formBytes        = 16 << 10
	registrationRate = 30 // per hour, instance-wide
	scopeName        = "mcp"
)

var (
	pkceValue    = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
	customScheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]{1,40}$`)
)

// Server holds pending authorization codes in memory. A restart drops them and
// the client simply starts authorization again.
type Server struct {
	store    *core.Store
	issuer   string
	resource string
	host     string

	// Registration and final approval publication share this guard; the code
	// mutex is never held during database work or grant issuance.
	clientLifecycle chan struct{}
	mu              sync.Mutex
	codes           map[string]pendingCode
	registrations   []time.Time
	now             func() time.Time
}

type pendingCode struct {
	clientID, redirectURI, challenge, resource string
	approver                                   core.OAuthApprover
	selections                                 []core.OAuthSelection
	expires                                    time.Time
	inFlight                                   bool
}

// AcceptsHost reports whether the OAuth browser API is served on host.
func (s *Server) AcceptsHost(host string) bool {
	return strings.EqualFold(host, s.host)
}

// New serves OAuth for the remote MCP resource at origin + "/mcp".
func New(store *core.Store, origin string) *Server {
	return &Server{store: store, issuer: origin, resource: origin + "/mcp", host: strings.TrimPrefix(origin, "https://"), clientLifecycle: make(chan struct{}, 1), codes: map[string]pendingCode{}, now: time.Now}
}

// ResourceMetadataURL is advertised in the /mcp bearer challenge.
func (s *Server) ResourceMetadataURL() string {
	return s.issuer + "/.well-known/oauth-protected-resource/mcp"
}

// Register mounts the OAuth endpoints. The consent page itself is a browser
// route at /oauth/authorize that calls the /api/v1/oauth/authorization API.
func (s *Server) Register(mux apiroutes.Registrar) {
	private := apiroutes.Private(mux)
	private.HandleFunc("/.well-known/oauth-protected-resource", s.public(s.protectedResource))
	private.HandleFunc("/.well-known/oauth-protected-resource/mcp", s.public(s.protectedResource))
	private.HandleFunc("/.well-known/oauth-authorization-server", s.public(s.authorizationServer))
	private.HandleFunc("/.well-known/oauth-authorization-server/mcp", s.public(s.authorizationServer))
	private.HandleFunc("/oauth/register", s.public(s.registerClient))
	private.HandleFunc("/oauth/token", s.public(s.token))
	private.HandleFunc("/oauth/revoke", s.public(s.revoke))
	private.HandleFunc("GET /api/v1/oauth/authorization", s.browser(s.describe))
	private.HandleFunc("GET /api/v1/oauth/authorization/projects/{project_id}/workers", s.browser(s.consentWorkerOptions))
	private.HandleFunc("POST /api/v1/oauth/authorization", s.browser(s.decide))
	private.HandleFunc("GET /api/v1/oauth/apps", s.browser(s.apps))
	private.HandleFunc("DELETE /api/v1/oauth/apps/{grant_id}", s.browser(s.disconnect))
	private.HandleFunc("GET /api/v1/oauth/apps/{grant_id}/projects/{project_id}/workers", s.browser(s.appWorkerOptions))
	private.HandleFunc("PUT /api/v1/oauth/apps/{grant_id}/projects/{project_id}/workers", s.browser(s.changeWorkers))
}

// public wraps endpoints used by MCP clients, including browser-based ones,
// with CORS and no-store. They never read cookies.
func (s *Server) public(next func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Mcp-Protocol-Version")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		if !strings.EqualFold(r.Host, s.host) {
			oauthError(w, http.StatusNotFound, "invalid_request", "This authorization server is unavailable on this host.")
			return
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

func (s *Server) browser(next func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !s.AcceptsHost(r.Host) {
			core.WriteError(w, core.Fail("not_found", "This authorization server is unavailable on this host.", 404))
			return
		}
		next(w, r)
	}
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": description})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) protectedResource(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "Use GET.")
		return
	}
	writeJSON(w, 200, map[string]any{
		"resource":                 s.resource,
		"authorization_servers":    []string{s.issuer},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{scopeName},
		"resource_name":            "FireController",
	})
}

func (s *Server) authorizationServer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "Use GET.")
		return
	}
	methods := []string{"none", "client_secret_post", "client_secret_basic"}
	writeJSON(w, 200, map[string]any{
		"issuer":                                         s.issuer,
		"authorization_endpoint":                         s.issuer + "/oauth/authorize",
		"token_endpoint":                                 s.issuer + "/oauth/token",
		"registration_endpoint":                          s.issuer + "/oauth/register",
		"revocation_endpoint":                            s.issuer + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          methods,
		"revocation_endpoint_auth_methods_supported":     methods,
		"scopes_supported":                               []string{scopeName},
		"authorization_response_iss_parameter_supported": true,
		"client_id_metadata_document_supported":          false,
	})
}

// validRedirect admits HTTPS, loopback HTTP (RFC 8252, any port) and
// private-use schemes of native apps. Fragments and credentials are refused.
func validRedirect(raw string) bool {
	if len(raw) == 0 || len(raw) > 512 || !utf8.ValidString(raw) || strings.ContainsFunc(raw, unicode.IsSpace) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || strings.Contains(raw, "#") || u.User != nil {
		return false
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		if port := u.Port(); port != "" {
			if _, err := strconv.ParseUint(port, 10, 16); err != nil {
				return false
			}
		}
	}
	// Callbacks cannot predeclare fields owned by an authorization response.
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	for _, key := range []string{"code", "error", "error_description", "error_uri", "state", "iss"} {
		if query.Has(key) {
			return false
		}
	}
	switch u.Scheme {
	case "https":
		return u.Hostname() != "" && u.Opaque == ""
	case "http":
		return loopback(u.Hostname()) && u.Opaque == ""
	case "javascript", "data", "file", "vbscript", "about", "blob", "ws", "wss", "ftp", "mailto", "tel", "sms":
		return false
	}
	return customScheme.MatchString(u.Scheme)
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// matchRedirect requires exact equality, except that a loopback HTTP redirect
// may use any port (RFC 8252 section 7.3).
func matchRedirect(registered []string, presented string) bool {
	if !validRedirect(presented) {
		return false
	}
	key, loopback := loopbackRedirectKey(presented)
	for _, candidate := range registered {
		if candidate == presented {
			return true
		}
		if loopback && validRedirect(candidate) {
			if other, ok := loopbackRedirectKey(candidate); ok && key == other {
				return true
			}
		}
	}
	return false
}

// loopbackRedirectKey compares original URI text, removing only the parsed
// port. It does not normalize the scheme, host, escaping, path or query.
func loopbackRedirectKey(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || !loopback(u.Hostname()) {
		return "", false
	}
	start := strings.Index(raw, "://")
	if start < 0 {
		return "", false
	}
	start += 3
	end := len(raw)
	if at := strings.IndexAny(raw[start:], "/?"); at >= 0 {
		end = start + at
	}
	authority := raw[start:end]
	if port := u.Port(); port != "" {
		authority = strings.TrimSuffix(authority, ":"+port)
	}
	return raw[:start] + authority + raw[end:], true
}

func (s *Server) registrationRetryAfter() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	cutoff := now.Add(-time.Hour)
	var oldest time.Time
	kept := s.registrations[:0]
	for _, at := range s.registrations {
		if at.After(cutoff) {
			kept = append(kept, at)
			if oldest.IsZero() || at.Before(oldest) {
				oldest = at
			}
		}
	}
	s.registrations = kept
	if len(kept) >= registrationRate {
		wait := oldest.Sub(cutoff)
		return int((wait-1)/time.Second) + 1
	}
	s.registrations = append(s.registrations, now)
	return 0
}

func (s *Server) registerClient(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "Use POST.")
		return
	}
	var body struct {
		RedirectURIs  []string `json:"redirect_uris"`
		ClientName    string   `json:"client_name"`
		AuthMethod    string   `json:"token_endpoint_auth_method"`
		GrantTypes    []string `json:"grant_types"`
		ResponseTypes []string `json:"response_types"`
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, formBytes))
	if err != nil || json.Unmarshal(data, &body) != nil {
		oauthError(w, 400, "invalid_client_metadata", "Send one JSON client registration of at most 16 KiB.")
		return
	}
	if len(body.RedirectURIs) == 0 || len(body.RedirectURIs) > 8 {
		oauthError(w, 400, "invalid_redirect_uri", "Register one to eight redirect URIs.")
		return
	}
	for _, uri := range body.RedirectURIs {
		if !validRedirect(uri) {
			oauthError(w, 400, "invalid_redirect_uri", "Redirect URIs must use HTTPS, loopback HTTP or a private-use scheme, without a fragment or OAuth response parameters.")
			return
		}
	}
	for _, grant := range body.GrantTypes {
		if grant != "authorization_code" && grant != "refresh_token" {
			oauthError(w, 400, "invalid_client_metadata", "Only the authorization_code and refresh_token grants are supported.")
			return
		}
	}
	for _, response := range body.ResponseTypes {
		if response != "code" {
			oauthError(w, 400, "invalid_client_metadata", "Only the code response type is supported.")
			return
		}
	}
	method := body.AuthMethod
	if method == "" {
		method = "client_secret_basic" // RFC 7591 default
	}
	if method != "none" && method != "client_secret_post" && method != "client_secret_basic" {
		oauthError(w, 400, "invalid_client_metadata", "Use token_endpoint_auth_method none, client_secret_post or client_secret_basic.")
		return
	}
	name := strings.TrimSpace(body.ClientName)
	if name == "" {
		name = "Unnamed client"
	}
	if utf8.RuneCountInString(name) > 80 || strings.ContainsFunc(name, unicode.IsControl) {
		oauthError(w, 400, "invalid_client_metadata", "Use a client_name of at most 80 printable characters.")
		return
	}
	if seconds := s.registrationRetryAfter(); seconds != 0 {
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		oauthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "Too many client registrations; try again later.")
		return
	}
	client, secret, err := s.registerRetainingCodes(r.Context(), name, method, body.RedirectURIs)
	if err != nil {
		oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "Client registration is unavailable.")
		return
	}
	response := map[string]any{
		"client_id": client.ID, "client_id_issued_at": s.now().Unix(), "client_name": client.Name,
		"redirect_uris": client.RedirectURIs, "token_endpoint_auth_method": client.AuthMethod,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
	}
	if secret != "" {
		response["client_secret"], response["client_secret_expires_at"] = secret, 0
	}
	writeJSON(w, http.StatusCreated, response)
}

// authorizationRequest is the validated front-channel request. Until the
// client and redirect are known, failures are shown on the page; after that
// they are returned to the client's redirect.
type authorizationRequest struct {
	client      core.OAuthClient
	redirectURI string
	challenge   string
	state       string
	resource    string
}

type requestFailure struct {
	redirect    bool
	code, about string
}

// Only backend-wide lookup failures are retryable. A damaged individual
// registration still takes the same non-disclosing path as an unknown ID.
func oauthClientLookupUnavailable(err error) bool {
	var failure *core.Error
	return errors.As(err, &failure) && (failure.Code == "overloaded" || failure.Code == "storage_unavailable")
}

const oauthClientUnavailableMessage = "Client registration lookup is temporarily unavailable."

func (f *requestFailure) consentError() error {
	if f.code == "temporarily_unavailable" {
		return core.Fail(f.code, f.about, http.StatusServiceUnavailable)
	}
	return core.Fail("invalid_authorization_request", f.about, http.StatusBadRequest)
}

func (s *Server) validResource(value string) bool {
	return value == s.resource
}

func validS256Challenge(value string) bool {
	if len(value) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return false
	}
	digest, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return err == nil && len(digest) == sha256.Size
}

// OAuth authorization/token requests must ignore unrecognized extensions.
func repeatedOAuthParameter(values url.Values, known ...string) (string, bool) {
	for _, key := range known {
		if occurrences, present := values[key]; present && len(occurrences) != 1 {
			return key, true
		}
	}
	return "", false
}

func (s *Server) parseAuthorization(ctx context.Context, q url.Values) (authorizationRequest, *requestFailure) {
	if key, repeated := repeatedOAuthParameter(q, "client_id", "redirect_uri"); repeated {
		return authorizationRequest{}, &requestFailure{false, "invalid_request", "Repeat no authorization parameter (" + key + ")."}
	}
	var req authorizationRequest
	client, err := s.store.LookupOAuthClient(ctx, q.Get("client_id"))
	if err != nil {
		if oauthClientLookupUnavailable(err) {
			return req, &requestFailure{false, "temporarily_unavailable", oauthClientUnavailableMessage}
		}
		return req, &requestFailure{false, "invalid_client", "This app is not registered with FireController. Start the connection again from the app."}
	}
	req.client = client
	redirect := q.Get("redirect_uri")
	if redirect == "" && len(client.RedirectURIs) == 1 {
		redirect = client.RedirectURIs[0]
	}
	if !matchRedirect(client.RedirectURIs, redirect) {
		return req, &requestFailure{false, "invalid_request", "The app's return address does not match its registration."}
	}
	req.redirectURI = redirect
	// Only a verified callback can receive a protocol error. Do not echo
	// ambiguous correlation state when the client supplied it more than once.
	if key, repeated := repeatedOAuthParameter(q, "state"); repeated {
		return req, &requestFailure{true, "invalid_request", "Repeat no authorization parameter (" + key + ")."}
	}
	req.state = q.Get("state")
	if len(req.state) > 2048 {
		return req, &requestFailure{true, "invalid_request", "The state parameter is too long."}
	}
	if key, repeated := repeatedOAuthParameter(q, "response_type", "code_challenge_method", "code_challenge", "resource", "scope"); repeated {
		return req, &requestFailure{true, "invalid_request", "Repeat no authorization parameter (" + key + ")."}
	}
	if q.Get("response_type") != "code" {
		return req, &requestFailure{true, "unsupported_response_type", "Only the code response type is supported."}
	}
	if q.Get("code_challenge_method") != "S256" || !validS256Challenge(q.Get("code_challenge")) {
		return req, &requestFailure{true, "invalid_request", "PKCE with code_challenge_method S256 is required."}
	}
	req.challenge = q.Get("code_challenge")
	if resource := q.Get("resource"); resource != "" {
		if !s.validResource(resource) {
			return req, &requestFailure{true, "invalid_target", "The requested resource is not served here."}
		}
		req.resource = resource
	}
	if len(q.Get("scope")) > 512 {
		return req, &requestFailure{true, "invalid_scope", "The requested scope is too long."}
	}
	return req, nil
}

func (s *Server) redirectWith(req authorizationRequest, values url.Values) string {
	u, _ := url.Parse(req.redirectURI)
	if req.state != "" {
		values.Set("state", req.state)
	}
	values.Set("iss", s.issuer)
	// Keep the registered query's byte spelling and ordering intact.
	if u.RawQuery != "" && !strings.HasSuffix(u.RawQuery, "&") {
		u.RawQuery += "&"
	}
	u.RawQuery += values.Encode()
	return u.String()
}

func host(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Host == "" {
		return u.Scheme + ":"
	}
	return u.Host
}

func parseAuthorizationQuery(raw string) (url.Values, error) {
	if len(raw) <= 8192 {
		if query, err := url.ParseQuery(raw); err == nil {
			return query, nil
		}
	}
	return nil, core.Fail("invalid_authorization_request", "The authorization request is malformed.", 400)
}

// describe returns what the consent page shows. It requires the browser-wide
// sign-in; without one the page asks the person to sign in first.
func (s *Server) describe(w http.ResponseWriter, r *http.Request) {
	query, err := parseAuthorizationQuery(r.URL.RawQuery)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	req, failure := s.parseAuthorization(r.Context(), query)
	if failure != nil && !failure.redirect {
		core.WriteError(w, failure.consentError())
		return
	}
	view := map[string]any{"client_name": req.client.Name, "redirect_host": host(req.redirectURI)}
	if failure != nil {
		// A redirectable OAuth error still requires a current browser sign-in,
		// but it does not need the project and worker roster.
		login, err := s.store.CurrentBrowserLogin(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		approver, err := s.store.OAuthConsentApprover(r.Context(), login, nil)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		view["consent_context"] = s.store.OAuthConsentContext(approver, r.URL.RawQuery)
		view["error_redirect"] = s.redirectWith(req, url.Values{"error": {failure.code}, "error_description": {failure.about}})
		core.WriteJSON(w, 200, view)
		return
	}

	approver, projects, err := s.store.OAuthConsentProjects(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if projects == nil {
		projects = []core.OAuthProject{}
	}
	view["projects"] = projects
	view["consent_context"] = s.store.OAuthConsentContext(approver, r.URL.RawQuery)
	core.WriteJSON(w, 200, view)
}

// decide records the person's answer. Approval stores a single-use code bound
// to the PKCE challenge, redirect and consented bindings.
func (s *Server) decide(w http.ResponseWriter, r *http.Request) {
	if err := core.BrowserSessionOrigin(r, true); err != nil {
		core.WriteError(w, err)
		return
	}
	var body struct {
		Request   string `json:"request"`
		Context   string `json:"consent_context"`
		Decision  string `json:"decision"`
		Selection []struct {
			ProjectID           string   `json:"project_id"`
			WorkerID            string   `json:"worker_id"`
			AdditionalWorkerIDs []string `json:"additional_worker_ids"`
			Access              string   `json:"access"`
		} `json:"projects"`
	}
	if err := core.ReadJSON(w, r, &body); err != nil {
		core.WriteError(w, err)
		return
	}
	query, err := parseAuthorizationQuery(body.Request)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	req, failure := s.parseAuthorization(r.Context(), query)
	if failure != nil && !failure.redirect {
		core.WriteError(w, failure.consentError())
		return
	}
	// The sign-in must be current for either answer, so a cross-site page
	// cannot use this endpoint to bounce a person through a denial.
	login, err := s.store.OAuthConsentLogin(r, body.Request, body.Context)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if failure != nil {
		core.WriteJSON(w, 200, map[string]string{"redirect_to": s.redirectWith(req, url.Values{"error": {failure.code}, "error_description": {failure.about}})})
		return
	}
	switch body.Decision {
	case "deny":
		core.WriteJSON(w, 200, map[string]string{"redirect_to": s.redirectWith(req, url.Values{"error": {"access_denied"}, "error_description": {"The request was declined."}})})
		return
	case "approve":
	default:
		core.WriteError(w, core.Fail("validation_failed", "Decide approve or deny.", 400))
		return
	}
	selections := make([]core.OAuthSelection, 0, len(body.Selection))
	for _, choice := range body.Selection {
		if choice.Access != "read" && choice.Access != "write" {
			core.WriteError(w, core.Fail("validation_failed", "Choose read or write access for each project.", 400))
			return
		}
		selections = append(selections, core.OAuthSelection{ProjectID: choice.ProjectID, WorkerID: choice.WorkerID, AdditionalWorkerIDs: choice.AdditionalWorkerIDs, Write: choice.Access == "write"})
	}
	approver, err := s.store.OAuthConsentApprover(r.Context(), login, selections)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	code, err := randomToken("fco_ac_")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if err := s.publishCode(r.Context(), digest(code), pendingCode{clientID: req.client.ID, redirectURI: req.redirectURI, challenge: req.challenge, resource: req.resource, approver: approver, selections: selections}); err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, 200, map[string]string{"redirect_to": s.redirectWith(req, url.Values{"code": {code}})})
}

func randomToken(prefix string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", core.Fail("internal_error", "Secure randomness is unavailable.", 500)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return string(sum[:])
}

func (s *Server) enterClientLifecycle(ctx context.Context) error {
	select {
	case s.clientLifecycle <- struct{}{}:
		// If both cases were ready, do not start work for a canceled caller.
		if err := ctx.Err(); err != nil {
			s.leaveClientLifecycle()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) leaveClientLifecycle() {
	<-s.clientLifecycle
}

func (s *Server) publishCode(ctx context.Context, key string, code pendingCode) error {
	if err := s.enterClientLifecycle(ctx); err != nil {
		return err
	}
	defer s.leaveClientLifecycle()
	// The initial consent check may predate registration reclamation. The
	// registered ID is immutable and cannot disappear between here and pinning.
	if _, err := s.store.LookupOAuthClient(ctx, code.clientID); err != nil {
		var failure *core.Error
		if errors.As(err, &failure) && failure.Code == "not_found" {
			return core.Fail("invalid_authorization_request", "The OAuth client is no longer registered.", 400)
		}
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneCodesLocked(now)
	if _, exists := s.codes[key]; exists || len(s.codes) >= codeLimit {
		return core.Fail("overloaded", "Too many pending approvals; try again shortly.", 503)
	}
	code.expires = now.Add(codeTTL)
	s.codes[key] = code
	return nil
}

func (s *Server) pruneCodesLocked(now time.Time) {
	for key, code := range s.codes {
		if !code.inFlight && !code.expires.After(now) {
			delete(s.codes, key)
		}
	}
}

func (s *Server) protectedClients() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneCodesLocked(s.now())
	seen := make(map[string]struct{}, len(s.codes))
	clients := make([]string, 0, len(s.codes))
	for _, code := range s.codes {
		if _, known := seen[code.clientID]; !known {
			seen[code.clientID] = struct{}{}
			clients = append(clients, code.clientID)
		}
	}
	return clients
}

func (s *Server) registerRetainingCodes(ctx context.Context, name, method string, redirects []string) (core.OAuthClient, string, error) {
	if err := s.enterClientLifecycle(ctx); err != nil {
		return core.OAuthClient{}, "", err
	}
	defer s.leaveClientLifecycle()
	return s.store.RegisterOAuthClient(ctx, name, method, redirects, s.protectedClients()...)
}

func (s *Server) reserveCode(key string) (pendingCode, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code, ok := s.codes[key]
	if !ok || code.inFlight || !code.expires.After(s.now()) {
		return pendingCode{}, false
	}
	code.inFlight = true
	s.codes[key] = code
	return code, true
}

func (s *Server) finishCode(key string, notAdmitted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code, ok := s.codes[key]
	if !ok || !code.inFlight {
		return
	}
	if notAdmitted && code.expires.After(s.now()) {
		code.inFlight = false
		s.codes[key] = code
		return
	}
	delete(s.codes, key)
}

func (s *Server) exchangeAuthorizationCode(ctx context.Context, clientID string, form url.Values) (tokens core.OAuthTokens, err error) {
	key := digest(form.Get("code"))
	pending, found := s.reserveCode(key)
	if !found {
		return tokens, invalidAuthorizationCode()
	}
	defer func() { s.finishCode(key, core.OAuthGrantNotAdmitted(err)) }()
	verifier := form.Get("code_verifier")
	challenge := sha256.Sum256([]byte(verifier))
	if pending.clientID != clientID || pending.redirectURI != form.Get("redirect_uri") && form.Get("redirect_uri") != "" ||
		!pkceValue.MatchString(verifier) || subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(challenge[:])), []byte(pending.challenge)) != 1 {
		return tokens, invalidAuthorizationCode()
	}
	return s.store.IssueOAuthGrant(ctx, pending.approver, clientID, pending.selections)
}

func invalidAuthorizationCode() error {
	return core.Fail("invalid_grant", "The authorization code is invalid, expired or already used.", 400)
}

func clientAuthenticationFailure(w http.ResponseWriter) (core.OAuthClient, bool) {
	// Basic is supported at this endpoint. Keep the same challenge for
	// every 401, without exposing the authentication method of any client.
	w.Header().Set("WWW-Authenticate", `Basic realm="FireController"`)
	oauthError(w, http.StatusUnauthorized, "invalid_client", "Client authentication failed.")
	return core.OAuthClient{}, false
}

// authenticateClient applies the client's registered token endpoint method.
func (s *Server) authenticateClient(w http.ResponseWriter, r *http.Request, form url.Values) (core.OAuthClient, bool) {
	id, secret, basic := r.BasicAuth()
	if basic {
		var err1, err2 error
		id, err1 = url.QueryUnescape(id)
		secret, err2 = url.QueryUnescape(secret)
		if err1 != nil || err2 != nil || form.Has("client_secret") || form.Has("client_id") && form.Get("client_id") != id {
			return clientAuthenticationFailure(w)
		}
	} else {
		id, secret = form.Get("client_id"), form.Get("client_secret")
	}
	client, err := s.store.LookupOAuthClient(r.Context(), id)
	if err != nil {
		if oauthClientLookupUnavailable(err) {
			oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", oauthClientUnavailableMessage)
			return core.OAuthClient{}, false
		}
		return clientAuthenticationFailure(w)
	}
	switch client.AuthMethod {
	case "none":
		if basic || secret != "" {
			return clientAuthenticationFailure(w)
		}
	case "client_secret_basic":
		if !basic || !client.CheckSecret(secret) {
			return clientAuthenticationFailure(w)
		}
	case "client_secret_post":
		if basic || !client.CheckSecret(secret) {
			return clientAuthenticationFailure(w)
		}
	default:
		return clientAuthenticationFailure(w)
	}
	return client, true
}

func readForm(w http.ResponseWriter, r *http.Request, known ...string) (url.Values, bool) {
	if r.Method != http.MethodPost {
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "Use POST.")
		return nil, false
	}
	if mediaType := strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]); !strings.EqualFold(mediaType, "application/x-www-form-urlencoded") {
		oauthError(w, 400, "invalid_request", "Send application/x-www-form-urlencoded.")
		return nil, false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, formBytes))
	if err != nil {
		oauthError(w, 400, "invalid_request", "The request body is too large.")
		return nil, false
	}
	form, err := url.ParseQuery(string(data))
	if err != nil {
		oauthError(w, 400, "invalid_request", "The request body is malformed.")
		return nil, false
	}
	if len(known) == 0 {
		// Preserve the separate revocation endpoint's existing form policy.
		for key := range form {
			known = append(known, key)
		}
	}
	if key, repeated := repeatedOAuthParameter(form, known...); repeated {
		oauthError(w, 400, "invalid_request", "Repeat no parameter ("+key+").")
		return nil, false
	}
	return form, true
}

// FireController grants only the single, case-sensitive MCP scope. A refresh
// request without a scope keeps that original scope.
func validRefreshScope(scope string) bool {
	return scope == "" || scope == scopeName
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	form, ok := readForm(w, r, "client_id", "client_secret", "grant_type", "code", "redirect_uri", "code_verifier", "resource", "refresh_token", "scope")
	if !ok {
		return
	}
	client, ok := s.authenticateClient(w, r, form)
	if !ok {
		return
	}
	if resource := form.Get("resource"); resource != "" && !s.validResource(resource) {
		oauthError(w, 400, "invalid_target", "The requested resource is not served here.")
		return
	}
	var tokens core.OAuthTokens
	var err error
	switch form.Get("grant_type") {
	case "authorization_code":
		tokens, err = s.exchangeAuthorizationCode(r.Context(), client.ID, form)
	case "refresh_token":
		if !validRefreshScope(form.Get("scope")) {
			oauthError(w, 400, "invalid_scope", "The requested scope is not granted.")
			return
		}
		tokens, err = s.store.RefreshOAuthGrant(r.Context(), client.ID, form.Get("refresh_token"))
	default:
		oauthError(w, 400, "unsupported_grant_type", "Use authorization_code or refresh_token.")
		return
	}
	if err != nil {
		var failure *core.Error
		if errors.As(err, &failure) && failure.Status < 500 {
			oauthError(w, 400, "invalid_grant", failure.Message)
			return
		}
		oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "Token issuance is temporarily unavailable.")
		return
	}
	writeJSON(w, 200, map[string]any{"access_token": tokens.Access, "token_type": "Bearer", "expires_in": tokens.ExpiresIn, "refresh_token": tokens.Refresh, "scope": scopeName})
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	client, ok := s.authenticateClient(w, r, form)
	if !ok {
		return
	}
	token := form.Get("token")
	if token == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "A token is required.")
		return
	}
	if err := s.store.RevokeOAuthToken(r.Context(), client.ID, token); err != nil {
		oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "Revocation is temporarily unavailable.")
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) apps(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["cursor"]) > 1 || len(query["limit"]) > 1 {
		core.WriteError(w, core.Fail("validation_failed", "Choose one Connected apps cursor and page size.", 400))
		return
	}
	limit := 50
	if q := query.Get("limit"); q != "" {
		limit, err = strconv.Atoi(q)
		if err != nil {
			core.WriteError(w, core.Fail("validation_failed", "Choose a page size from 1 to 200.", 400))
			return
		}
	}
	page, err := s.store.ListOAuthApps(r, query.Get("cursor"), limit)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, 200, page)
}

func (s *Server) consentWorkerOptions(w http.ResponseWriter, r *http.Request) {
	query, err := core.QueryKeys(r, "validation_failed", "request", "cursor", "consent_context")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if len(query["request"]) != 1 || len(query["cursor"]) > 1 || len(query["consent_context"]) > 1 {
		core.WriteError(w, core.Fail("validation_failed", "Provide one authorization request and at most one worker cursor.", 400))
		return
	}
	values, err := parseAuthorizationQuery(query.Get("request"))
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, failure := s.parseAuthorization(r.Context(), values); failure != nil {
		core.WriteError(w, failure.consentError())
		return
	}
	page, err := s.store.OAuthConsentWorkerOptions(r, r.PathValue("project_id"), query.Get("cursor"), query.Get("request"), query.Get("consent_context"))
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, 200, page)
}

func (s *Server) appWorkerOptions(w http.ResponseWriter, r *http.Request) {
	query, err := core.QueryKeys(r, "validation_failed", "cursor")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if len(query["cursor"]) > 1 {
		core.WriteError(w, core.Fail("validation_failed", "Provide at most one worker cursor.", 400))
		return
	}
	s.writeWorkerOptions(w, r, r.PathValue("grant_id"), query.Get("cursor"))
}

func (s *Server) writeWorkerOptions(w http.ResponseWriter, r *http.Request, appID, cursor string) {
	page, err := s.store.OAuthWorkerOptions(r, appID, r.PathValue("project_id"), cursor)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, 200, page)
}

func (s *Server) changeWorkers(w http.ResponseWriter, r *http.Request) {
	var body struct {
		All               bool     `json:"all"`
		WorkerIDs         []string `json:"worker_ids"`
		ExpectedWorkerIDs []string `json:"expected_worker_ids"`
	}
	if err := core.ReadJSON(w, r, &body); err != nil {
		core.WriteError(w, err)
		return
	}
	id, project := r.PathValue("grant_id"), r.PathValue("project_id")
	changed, err := s.store.ChangeOAuthAppWorkersResult(r, id, project, body.All, body.ExpectedWorkerIDs, body.WorkerIDs)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, 200, map[string]any{"id": id, "project_id": project, "changed": changed})
}

func (s *Server) disconnect(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("grant_id")
	if err := s.store.DisconnectOAuthApp(r, id); err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, 200, map[string]any{"id": id, "disconnected": true})
}
