package client

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

const maxResponseBytes = 4 << 20
const requestTimeout = 5 * time.Second
const bootstrapTimeout = 2 * requestTimeout

// SourceRefreshBudget returns the total budget for an already validated source
// wait preference. Argument validation remains with the command or request.
func SourceRefreshBudget(waitSeconds int) time.Duration {
	return providerWaitBudget(waitSeconds)
}

type Client struct {
	identity              profile.Context
	sessionID             string
	base                  *url.URL
	token, credentialFile string
	http                  *http.Client
	transport             *http.Transport
	borrowedTransport     bool
	waitTransports        *waitTransportCache
	wakeObserver          WakeStreamObserver
}

func New(ctx context.Context, binding profile.Binding) (*Client, error) {
	return newClient(ctx, binding, nil)
}

func newClient(ctx context.Context, binding profile.Binding, pool *TransportPool) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, contextError(err)
	}
	if binding.CredentialFile == "" {
		return nil, invalidBinding()
	}
	base, err := validateBinding(binding.Context, binding.Context.ServerURL)
	if err != nil {
		return nil, err
	}
	token, err := readCredential(binding.CredentialFile)
	if err != nil {
		return nil, err
	}
	return connect(ctx, binding.Context, base, token, binding.CredentialFile, pool)
}

// NewConnector uses a request-owned credential and the daemon's literal
// loopback address. The reported service identity remains the public origin.
func NewConnector(ctx context.Context, identity profile.Context, destination, token string, pool *TransportPool) (*Client, error) {
	base, err := validateBinding(identity, destination)
	if err != nil {
		return nil, err
	}
	if base.Scheme != "http" || !net.ParseIP(base.Hostname()).IsLoopback() || base.Port() == "" || base.Path != "" || token == "" {
		return nil, invalidBinding()
	}
	return connect(ctx, identity, base, token, "", pool)
}

func validateBinding(identity profile.Context, destination string) (*url.URL, error) {
	base, err := url.Parse(destination)
	if err != nil || !safeURL(base, destination) || !cleanText(identity.Profile, 256) || !validID(identity.InstanceID) || !validID(identity.ProjectID) || !validID(identity.WorkerID) {
		return nil, invalidBinding()
	}
	return base, nil
}

func invalidBinding() error {
	return fail("binding_invalid", "The service profile must contain a safe URL and explicit bounded identities.", "Correct the selected private profile.", 0)
}

func connect(ctx context.Context, identity profile.Context, base *url.URL, token, credentialFile string, pool *TransportPool) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, contextError(err)
	}
	var err error
	var transport *http.Transport
	var sessionID string
	waitTransports := &waitTransportCache{}
	if pool == nil {
		sessionID, err = newConnectionID()
		if err != nil {
			return nil, err
		}
		transport = newTransport()
	} else {
		transport, sessionID, waitTransports, err = pool.borrow()
		if err != nil {
			return nil, err
		}
	}
	c := &Client{sessionID: sessionID, identity: identity, base: base, token: token, credentialFile: credentialFile, transport: transport, borrowedTransport: pool != nil, waitTransports: waitTransports, http: &http.Client{Transport: transport, Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	var instance struct {
		InstanceID string `json:"instance_id"`
	}
	if err = c.verifyInstance(ctx, &instance); err != nil {
		c.Close()
		// Only the identity read was sent, never the caller's selected write.
		var failure *Error
		if errors.As(err, &failure) {
			copy := *failure
			copy.Message = "Service identity verification failed; the requested operation was not sent. " + failure.Message
			copy.Action = failure.Action + " Then retry the original operation. For writes, retain the exact request, idempotency key and binding. This attempt sent no write; an earlier uncertain attempt may still need same-key recovery."
			if transientIdentityFailure(failure) && ctx.Err() == nil {
				copy.Message = "The service is temporarily unavailable; this attempt did not send the selected operation."
				copy.Action = "Retry the selected operation when the service is available, retaining its original request, idempotency key and binding. For any earlier uncertain write, recover that write using its exact same request body, idempotency key and binding; this failed identity check does not establish its outcome."
				if failure.Code == "connection_failed" {
					copy.Message = "The service connection failed after bounded retries; this attempt did not send the selected operation."
					copy.Action = "Check the configured service address, TLS and transport. " + copy.Action
				}
			}
			err = &copy
		}
		return nil, err
	}
	if instance.InstanceID != identity.InstanceID {
		c.Close()
		return nil, fail("instance_mismatch", "The service instance does not match the selected profile.", "Verify the service and explicitly update the private profile if its identity changed.", 409)
	}
	return c, nil
}

// Only this bootstrap GET may be repeated. The selected operation has not been
// dispatched; every attempt retains the same credential and instance pin.
func (c *Client) verifyInstance(ctx context.Context, instance any) error {
	return c.verifyInstanceWithWait(ctx, instance, waitIdentityRetry)
}

// The private wait seam keeps bounded retry/cancellation tests deterministic.
func (c *Client) verifyInstanceWithWait(ctx context.Context, instance any, wait func(context.Context, time.Duration) error) error {
	ctx, cancel := context.WithTimeout(ctx, bootstrapTimeout)
	defer cancel()
	delay := 250 * time.Millisecond
	for attempt := 0; ; attempt++ {
		// Keep the authenticated connection for the selected operation. A slow
		// first dial/TLS handshake may use the remaining bootstrap budget rather
		// than being abandoned at the ordinary operation's five-second limit.
		err := c.requestWithTimeout(ctx, http.MethodGet, []string{"api", "v1", "instance"}, nil, false, "", nil, http.StatusOK, false, instance, maxResponseBytes, decodeResponse, nil, bootstrapTimeout)
		var failure *Error
		if err == nil || !errors.As(err, &failure) || !transientIdentityFailure(failure) {
			return err
		}
		// Cancellation can arrive after a transient response was classified.
		// Preserve its cause even when this was the final allowed attempt.
		if err := ctx.Err(); err != nil {
			return contextError(err)
		}
		if attempt >= 6 {
			return err
		}
		if err := wait(ctx, delay); err != nil {
			return contextError(err)
		}
		delay = min(delay*2, 2*time.Second)
	}
}

func transientIdentityFailure(failure *Error) bool {
	if failure.Status == 401 || failure.Status == 403 || failure.Status == 404 {
		return false
	}
	switch failure.Code {
	case "unauthorized", "forbidden", "not_found", "instance_mismatch", "invalid_response", "redirect_rejected", "tls_verification_failed":
		return false
	}
	return failure.Code == "connection_failed" || failure.Code == "deadline_exceeded" || failure.Status == 502 || failure.Status == 503 || failure.Status == 504
}

// Certificate verification failures are terminal for reads, not reconnectable outages.
// Keep mutation outcome handling separate: a transport error is not proof that
// an earlier attempt of the caller's original write did not execute.
func tlsVerificationFailure(err error) bool {
	var certificate *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var roots x509.SystemRootsError
	return errors.As(err, &certificate) || errors.As(err, &authority) || errors.As(err, &hostname) || errors.As(err, &invalid) || errors.As(err, &roots)
}

func waitIdentityRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func newConnectionID() (string, error) {
	var session [16]byte
	if _, err := rand.Read(session[:]); err != nil {
		return "", fail("client_unavailable", "A client connection identity could not be created.", "Retry client setup.", 0)
	}
	return hex.EncodeToString(session[:]), nil
}

func (c *Client) Close() {
	if !c.borrowedTransport {
		c.transport.CloseIdleConnections()
		c.waitTransports.close()
	}
}
func (c *Client) Identity() profile.Context { return c.identity }

func fail(code, message, action string, status int) *Error {
	return &Error{Code: code, Message: message, Action: action, Status: status}
}
func invalidResponse() *Error {
	return fail("invalid_response", "The service returned an invalid or oversized JSON response.", "Compare MCP context.client_source_revision with the installed bound CLI context.client_source_revision. Updating a launcher does not replace a running MCP process; reconnect an older session through its host. If revisions match, report the resource ID and this error to the controller owner. Do not request another provider review to repair a read.", 0)
}
func validation() *Error {
	return fail("validation_failed", "The read requires valid bounded identities, filters and pagination options.", "Use explicit resource IDs and a limit from 1 to 100.", 400)
}
func contextError(err error) *Error {
	if errors.Is(err, context.Canceled) {
		return fail("canceled", "The service read was canceled.", "Retry the read when needed; no mutation was requested.", 0)
	}
	return fail("deadline_exceeded", "The service read deadline expired.", "Check the service connection and retry the read when needed.", 0)
}

// Transport and enclosing-context timers can expire in either order. Keep
// timeout classification stable without waiting for another timer to fire.
func requestContextError(ctx context.Context, err error) error {
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	var timed net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timed) && timed.Timeout() {
		return context.DeadlineExceeded
	}
	return nil
}

func mutationContextError(err error, operation string, unknown bool) *Error {
	code := "deadline_exceeded"
	message := "The " + operation + " request deadline expired."
	if errors.Is(err, context.Canceled) {
		code = "canceled"
		message = "The " + operation + " request was canceled."
	}
	result := fail(code, message, mutationAction(), 0)
	result.OutcomeUnknown = unknown
	return result
}

func mutationAction() string {
	return "Check the service, then retry with the exact same idempotency key, request body and selected binding."
}

func unknownMutation(code, message string, status int) *Error {
	result := fail(code, message, mutationAction(), status)
	result.OutcomeUnknown = true
	return result
}

func unknownRequest(code, operation, reason string, status int) *Error {
	return unknownMutation(code, "The "+operation+" "+reason+"; its outcome is unknown.", status)
}

func requestOperation(method string, segments []string) string {
	if len(segments) < 5 {
		return "service mutation"
	}
	resource := segments[4:]
	if method == http.MethodPost && len(resource) == 4 && resource[0] == "reviews" && resource[1] == "external-hosted" && resource[3] == "settlement" {
		return "Hosted settlement"
	}
	if len(resource) == 1 && resource[0] == "jobs" {
		return "job creation"
	}
	if len(resource) == 2 && resource[0] == "jobs" && method == http.MethodPatch {
		return "job update"
	}
	if len(resource) == 1 && resource[0] == "messages" {
		return "message send"
	}
	if len(resource) == 3 && resource[0] == "messages" {
		if resource[2] == "seen" {
			return "message seen update"
		}
		if resource[2] == "ack" {
			return "message acknowledgment"
		}
	}
	return "service mutation"
}

func cleanText(value string, max int) bool {
	return value != "" && len(value) <= max && value == strings.TrimSpace(value) && utf8.ValidString(value)
}
func validID(value string) bool {
	if !cleanText(value, 128) || value == "." || value == ".." || strings.ContainsAny(value, "/\\%?#") {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ValidID admits a bounded resource identity without normalization. Transports
// use the same guard before loading credentials or constructing a client.
func ValidID(value string) bool { return validID(value) }
func safeURL(u *url.URL, raw string) bool {
	if u == nil || !cleanText(raw, 4096) || strings.Contains(raw, "#") || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	return u.Scheme == "http" && (strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback())
}

func readCredential(path string) (string, error) {
	invalid := fail("credential_invalid", "The credential must be a private regular file containing one bounded bearer token.", "Use an owner-private credential file referenced by the selected profile.", 0)
	info, err := os.Lstat(path)
	if err != nil {
		return "", fail("credential_unreadable", "The referenced credential file is unavailable.", "Check the private credential reference and its read permissions.", 0)
	}
	if !privateFile(info) {
		return "", invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fail("credential_unreadable", "The referenced credential file could not be opened.", "Check the private credential reference and its read permissions.", 0)
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !privateFile(info) {
		return "", invalid
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 {
		return "", invalid
	}
	token := strings.TrimSpace(string(data))
	if token == "" || len(token) > 256 {
		return "", invalid
	}
	for _, r := range token {
		if r < 33 || r > 126 {
			return "", invalid
		}
	}
	return token, nil
}
func privateFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Size() <= 4096 && (runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0)
}

func (c *Client) get(ctx context.Context, segments []string, query url.Values, scoped bool, dst any) error {
	return c.request(ctx, http.MethodGet, segments, query, scoped, "", nil, http.StatusOK, false, dst)
}

func (c *Client) request(ctx context.Context, method string, segments []string, query url.Values, scoped bool, key string, body []byte, expectedStatus int, mutation bool, dst any) error {
	return c.requestBounded(ctx, method, segments, query, scoped, key, body, expectedStatus, mutation, dst, maxResponseBytes, decodeResponse)
}

func decodeResponse(data []byte, dst any) error {
	if err := strictjson.Decode(data, dst); err != nil {
		return err
	}
	if !completeShape(data, dst) {
		return strictjson.ErrSyntax
	}
	return nil
}

func (c *Client) requestBounded(ctx context.Context, method string, segments []string, query url.Values, scoped bool, key string, body []byte, expectedStatus int, mutation bool, dst any, maxBytes int, decode func([]byte, any) error) error {
	return c.requestBoundedOptions(ctx, method, segments, query, scoped, key, body, expectedStatus, mutation, dst, maxBytes, decode, nil)
}

// sourceWaitOptions is shared by explicit bounded provider waits. Each domain
// validates its own limit before transport; ordinary request budgets and shared
// transport state remain unchanged.
// readFacts opts a read (or a guarded health report receipt) into optional
// retained facts. It is not a wait or watch handshake.
type readFacts struct {
	healthReportIdentity bool
	ciAssessment         bool
	mergeGateHold        bool // The merge gate hold reason on a readiness read.
}

type sourceWaitOptions struct {
	reviewWatch        bool // Recognize only the old router's exact plain 404 for this read.
	workerLaunch       bool // Recognize old router 404s on the host launch queue.
	deploymentDraining *bool
	queuedCause        *string
	queuedReservation  **queuedReservation
	reviewBlockers     bool
	operationEvidence  bool
	operationWait      bool
	hostedQuery        bool
	hostedObserver     bool
	sourceRefusalV4    bool
	ciWatchChange      bool
	ciFailedTests      bool
	ciFailedJobs       bool
	ciWorkflowDetails  bool
	ciMainJobDetails   bool
	incomingRoutes     bool // Opt into open incoming-route counts on CI and review waits.
	reviewProgress     bool // Ask for the same wait and queue detail the website reads.
	runDetails         bool // Ask for current finding counts and times on run summaries.
	ownPendingFixes    bool // Opt into the PR's own accepted-unfixed and undecided findings on CI and review waits.
	mergeGateHold      bool // Opt into the merge gate hold reason on CI waits.
	seconds            int
	status             *int
	budget             time.Duration // Optional domain-owned budget; zero preserves existing waits.
}

func (c *Client) requestBoundedOptions(ctx context.Context, method string, segments []string, query url.Values, scoped bool, key string, body []byte, expectedStatus int, mutation bool, dst any, maxBytes int, decode func([]byte, any) error, wait *sourceWaitOptions) error {
	return c.requestWithTimeout(ctx, method, segments, query, scoped, key, body, expectedStatus, mutation, dst, maxBytes, decode, wait, requestTimeout)
}

func (c *Client) requestWithTimeout(ctx context.Context, method string, segments []string, query url.Values, scoped bool, key string, body []byte, expectedStatus int, mutation bool, dst any, maxBytes int, decode func([]byte, any) error, wait *sourceWaitOptions, timeout time.Duration) error {
	return c.requestWithCapabilities(ctx, method, segments, query, scoped, key, body, expectedStatus, mutation, dst, maxBytes, decode, wait, timeout, readFacts{})
}

func (c *Client) requestWithCapabilities(ctx context.Context, method string, segments []string, query url.Values, scoped bool, key string, body []byte, expectedStatus int, mutation bool, dst any, maxBytes int, decode func([]byte, any) error, wait *sourceWaitOptions, timeout time.Duration, facts readFacts) error {
	return c.requestWithResponseBudgets(ctx, method, segments, query, scoped, key, body, expectedStatus, mutation, dst, maxBytes, min(maxBytes, 64<<10), decode, wait, timeout, facts)
}

// Distinguish an endpoint's success receipt budget from its structured refusal
// budget. Callers opt in explicitly; ordinary response limits are unchanged.
func (c *Client) requestWithResponseBudgets(ctx context.Context, method string, segments []string, query url.Values, scoped bool, key string, body []byte, expectedStatus int, mutation bool, dst any, maxBytes, maxErrorBytes int, decode func([]byte, any) error, wait *sourceWaitOptions, timeout time.Duration, facts readFacts) error {
	operation := requestOperation(method, segments)
	if err := ctx.Err(); err != nil {
		if mutation {
			return mutationContextError(err, operation, false)
		}
		return contextError(err)
	}
	u := *c.base
	escaped := strings.TrimRight(u.EscapedPath(), "/")
	for _, segment := range segments {
		escaped += "/" + url.PathEscape(segment)
	}
	u.Path, _ = url.PathUnescape(escaped)
	u.RawPath = escaped
	u.RawQuery = query.Encode()
	if wait != nil {
		if parent, ok := ctx.Deadline(); mutation && ok && wait.seconds > 0 {
			// Bootstrap shares the caller budget. Leave an ordinary response
			// margin so committed work can return its original pending receipt.
			fit := int(max(0, time.Until(parent)-requestTimeout) / time.Second)
			if fit < wait.seconds {
				reduced := *wait
				reduced.seconds = fit
				wait = &reduced
			}
		}
		timeout = providerWaitBudget(wait.seconds)
		if wait.budget > 0 {
			timeout = wait.budget
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, u.String(), strings.NewReader(string(body)))
	if err != nil {
		return validation()
	}
	if method == http.MethodGet && len(segments) >= 5 && segments[4] == "workers" {
		r.Header.Set("X-FC-Worker-Lifecycle", "1")
	}
	if method == http.MethodGet && inboxOriginPath(segments) {
		r.Header.Set("X-FC-Inbox-Origin", "controller-v1")
	}
	if method == http.MethodGet && queuePriorityPath(segments) {
		r.Header.Set("X-FC-Queue-Priority", "v1")
		r.Header.Set("X-FC-CI-Timing", "v1")
	}
	if method == http.MethodGet && jobReadPath(segments) {
		r.Header.Set("X-FC-Job-Writers", "2")
		r.Header.Set("X-FC-Job-Questions", "1")
		r.Header.Set("X-FC-Job-Files", "1")
		r.Header.Set("X-FC-Job-People", "1")
		r.Header.Set("X-FC-Job-Visitors", "1")
		r.Header.Set("X-FC-Job-Finish", "1")
		r.Header.Set("X-FC-Job-Summary-Revision", "1")
		r.Header.Set("X-FC-Job-Closing", "1")
	}
	if method == http.MethodGet && len(segments) == 5 && segments[4] == "jobs" {
		r.Header.Set("X-FC-Job-Finish", "1")
		r.Header.Set("X-FC-Job-Closing", "1")
	}
	if method == http.MethodGet && len(segments) == 5 && segments[4] == "changes" {
		r.Header.Set("X-FC-Job-Closing", "1")
	}
	if method == http.MethodPost && len(segments) == 8 && segments[4] == "wake" && segments[5] == "launches" && segments[7] == "register-wake" {
		r.Header.Set(workerspawn.WakeClaimGenerationHeader, "1")
	}
	if method == http.MethodGet && wakeDigestPath(segments) {
		r.Header.Set("X-FC-Wake-Branches", "1")
	}
	if mutation {
		// Go's transport can replay requests carrying Idempotency-Key when
		// GetBody is available. Only the caller may retry after an uncertain
		// outcome, so keep the body single-shot.
		r.GetBody = nil
		r.Header.Set("X-FC-Worker-Notice", "1")
	}
	r.Header.Set("Accept", "application/json")
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("X-FC-Instance", c.identity.InstanceID)
	if method == http.MethodGet && (len(segments) == 3 || len(segments) == 4) && segments[2] == "projects" {
		r.Header.Set("X-FC-Project-Published", "1")
	}
	// Assessment facts are optional retained data, not a wait or watch handshake.
	if facts.healthReportIdentity {
		r.Header.Set(healthidentity.ReportIdentityHeader, "1")
	}
	if facts.ciAssessment {
		r.Header.Set("X-FC-CI-Watch", "change-v3")
	}
	if facts.mergeGateHold {
		r.Header.Set("X-FC-Merge-Gate-Hold", "1")
	}
	if wait != nil {
		if !wait.reviewProgress && !wait.runDetails {
			r.Header.Set("Prefer", "wait="+strconv.Itoa(wait.seconds))
		}
		if wait.ciWatchChange {
			r.Header.Set("X-FC-CI-Watch", "change-v3")
		}
		if wait.ciFailedTests {
			r.Header.Set("X-FC-CI-Failed-Tests", "1")
		}
		if wait.ciWatchChange {
			r.Header.Set("X-FC-CI-Code-Change", "1")
		}
		if wait.ciFailedJobs {
			r.Header.Set("X-FC-CI-Failed-Jobs", "1")
		}
		if wait.ciMainJobDetails {
			r.Header.Set("X-FC-CI-Workflow-Details", "4")
		} else if wait.ciWorkflowDetails {
			r.Header.Set("X-FC-CI-Workflow-Details", "3")
		}
		if wait.incomingRoutes {
			r.Header.Set("X-FC-Incoming-Routes", "1")
			r.Header.Set("X-FC-Hosted-Running", "1")
		}
		if wait.ownPendingFixes || wait.reviewProgress {
			r.Header.Set("X-FC-Subagent-Findings", "1")
		}
		if wait.ownPendingFixes {
			r.Header.Set("X-FC-Own-Pending-Fixes", "1")
			r.Header.Set("X-FC-Own-Undecided-Findings", "1")
		}
		if wait.mergeGateHold {
			r.Header.Set("X-FC-Merge-Gate-Hold", "1")
		}

		if wait.reviewProgress {
			r.Header.Set("X-FC-Operation-Wait", "5")
			r.Header.Set("X-FC-Review-Queue-Details", "v3")
			r.Header.Set("X-FC-Review-Fix-Status", "v2")
		}
		if wait.runDetails {
			r.Header.Set("X-FC-Review-Start", "v2")
			r.Header.Set("X-FC-Run-Lines", "1")
			r.Header.Set("X-FC-Run-Round", "1")
		}
		if wait.reviewBlockers {
			r.Header.Set("X-FC-Review-Blockers", "true")
		}
		if wait.sourceRefusalV4 {
			r.Header.Set("X-FC-Source-Refusal", "v4")
		}
		if wait.operationWait {
			r.Header.Set("X-FC-Operation-Wait", "7")
		}
		if wait.hostedQuery {
			r.Header.Set("X-FC-Hosted-Query", "2")
		}
		if wait.hostedObserver && method == http.MethodGet {
			r.Header.Set("X-FC-Hosted-Observer", "1")
		}
		if wait.operationEvidence {
			r.Header.Set("X-FC-Operation-Evidence", "true")
			r.Header.Set("X-FC-Source-Refusal", "v4")
		}
	}
	if len(body) != 0 {
		r.Header.Set("Content-Type", "application/json")
	}
	if mutation {
		r.Header.Set("Idempotency-Key", key)
	}
	if scoped {
		// A manager's ForProject client has no acting worker there.
		if c.identity.WorkerID != "" {
			r.Header.Set("X-FC-Worker", c.identity.WorkerID)
		}
		r.Header.Set("X-FC-Session", c.sessionID)
	}
	if err := ctx.Err(); err != nil {
		if mutation {
			return mutationContextError(err, operation, false)
		}
		return contextError(err)
	}
	httpClient := c.http
	if wait != nil || timeout > requestTimeout {
		ownedClient := *c.http
		ownedClient.Timeout = timeout
		// The shared transport stops waiting for headers after requestTimeout.
		// Whatever has a longer budget answers only when its work is done (a big
		// job log, a page picture), so it needs its own header deadline. The
		// identity read keeps the shared connection for the operation after it.
		if wait != nil && timeout > requestTimeout || timeout > bootstrapTimeout {
			var cache *waitTransportCache
			if !mutation {
				cache = c.waitTransports
			}
			waitTransport, release := cache.lease(c.transport, timeout)
			defer release()
			ownedClient.Transport = waitTransport
		}
		httpClient = &ownedClient
	}
	response, err := httpClient.Do(r)
	if err != nil {
		if cause := requestContextError(ctx, err); cause != nil {
			if mutation {
				return mutationContextError(cause, operation, true)
			}
			return contextError(cause)
		}
		if mutation {
			return unknownRequest("connection_failed", operation, "request connection failed", 0)
		}
		if tlsVerificationFailure(err) {
			return fail("tls_verification_failed", "The service certificate could not be verified.", "Check the configured service address, TLS and transport before retrying.", 0)
		}
		return fail("connection_failed", "The service connection failed.", "Check the configured service address and transport.", 0)
	}
	defer response.Body.Close()
	if wait != nil && wait.queuedCause != nil {
		*wait.queuedCause = recognizedQueuedCause(response.Header.Get("X-FC-Review-Queued"))
		if wait.queuedReservation != nil {
			*wait.queuedReservation = readQueuedReservation(response.Header, *wait.queuedCause)
		}
	}
	if wait != nil && wait.deploymentDraining != nil {
		*wait.deploymentDraining = response.Header.Get("X-FC-Deployment-Draining") == "true"
	}
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		if mutation {
			return unknownRequest("redirect_rejected", operation, "request was redirected", response.StatusCode)
		}
		return fail("redirect_rejected", "The service attempted an unsupported redirect.", "Configure the final service address; credentials are not forwarded through redirects.", response.StatusCode)
	}
	media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if wait != nil && (wait.reviewWatch || wait.workerLaunch) && response.StatusCode == http.StatusNotFound && err == nil && media == "text/plain" && response.Header.Get("Content-Encoding") == "" {
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 64))
		if readErr != nil {
			if cause := requestContextError(ctx, readErr); cause != nil {
				return contextError(cause)
			}
			return invalidResponse()
		}
		if string(body) == "404 page not found\n" {
			if wait.workerLaunch {
				return workerLaunchRouteUnavailable()
			}
			return fail("unsupported_operation", "Review watch is unavailable at this service route.", "Use matching deployed server and client releases; reconnect an older MCP session after installation. No review watch is active. Existing reviews operations and reviews operation reads remain available.", http.StatusNotFound)
		}
		return invalidResponse()
	}
	if err != nil || media != "application/json" || response.Header.Get("Content-Encoding") != "" {
		if response.StatusCode >= 500 && response.StatusCode < 600 {
			if mutation {
				return unknownRequest("service_unavailable", operation, "returned a service error", response.StatusCode)
			}
			return fail("service_unavailable", "The service returned an HTTP server error.", "Check the service and retry the read when it is available.", response.StatusCode)
		}
		if mutation {
			return unknownRequest("invalid_response", operation, "response was invalid", response.StatusCode)
		}
		return invalidResponse()
	}
	responseLimit := maxBytes
	success := response.StatusCode == expectedStatus || wait != nil && response.StatusCode == http.StatusOK
	if !success {
		responseLimit = maxErrorBytes
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, int64(responseLimit)+1))
	if err != nil {
		if cause := requestContextError(ctx, err); cause != nil {
			if mutation {
				return mutationContextError(cause, operation, true)
			}
			return contextError(cause)
		}
		if mutation {
			return unknownRequest("invalid_response", operation, "response could not be read", response.StatusCode)
		}
		return invalidResponse()
	}
	if len(data) > responseLimit {
		if mutation {
			return unknownRequest("invalid_response", operation, "response was oversized", response.StatusCode)
		}
		return invalidResponse()
	}
	if !success {
		if mutation && response.StatusCode >= 400 && response.StatusCode < 600 {
			if refusal, valid := c.serviceError(data, response.StatusCode); valid {
				if wait != nil && sourceResponseOutcomeUnknown(data) {
					refusal.OutcomeUnknown = true
					refusal.Action = mutationAction()
				}
				if response.StatusCode >= 500 {
					refusal.Message = "The " + operation + " returned a service error; its outcome is unknown."
					refusal.Action = mutationAction()
					refusal.OutcomeUnknown = true
				}
				return refusal
			}
		}
		if mutation {
			return unknownRequest("unexpected_status", operation, "returned an unexpected status", response.StatusCode)
		}
		failure, valid := c.serviceError(data, response.StatusCode)
		if valid && wait != nil && wait.workerLaunch && response.StatusCode == http.StatusNotFound &&
			failure.Code == "not_found" && workerLaunchRouterRefusal(data) {
			return workerLaunchRouteUnavailable()
		}
		return failure
	}
	if wait != nil && wait.status != nil {
		*wait.status = response.StatusCode
	}
	if wait != nil && wait.ciWatchChange && (len(response.Header.Values("X-FC-CI-Watch")) != 1 || response.Header.Get("X-FC-CI-Watch") != "change-v3") {
		return fail("unsupported_operation", "The service did not acknowledge CI watch change-v3.", "Use matching deployed server and client releases; deploy the backend before installing this client. Passed-result rearming is unconfirmed. No automatic retry or fallback was attempted.", response.StatusCode)
	}
	if wait != nil && wait.ciMainJobDetails && (len(response.Header.Values("X-FC-CI-Workflow-Details")) != 1 || response.Header.Get("X-FC-CI-Workflow-Details") != "4") {
		return fail("unsupported_operation", "The service did not acknowledge CI workflow details v4.", "Use matching server and client releases to watch an exact job. No automatic retry or fallback was attempted.", response.StatusCode)
	}
	if decode(data, dst) != nil || c.hasSensitive(dst) {
		if mutation {
			return unknownRequest("invalid_response", operation, "receipt was invalid", response.StatusCode)
		}
		return invalidResponse()
	}
	return nil
}

type serviceFailure struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details any    `json:"details,omitempty"`
	} `json:"error"`
	RequestID string `json:"request_id"`
}

func (c *Client) serviceError(data []byte, status int) (*Error, bool) {
	var value serviceFailure
	if len(data) > 64<<10 || strictjson.Decode(data, &value) != nil || !completeShape(data, &value) || !safeCode(value.Error.Code) || len(value.Error.Message) > 512 || !validID(value.RequestID) {
		return invalidResponse(), false
	}
	details, err := json.Marshal(value.Error.Details)
	if err != nil || c.hasSensitive(&value) {
		return invalidResponse(), false
	}
	// Three groups of twenty 128-byte identities can exceed the ordinary
	// detail budget. Allow only the validated blocker shape in a 48 KiB
	// envelope, including worst-case six-byte JSON escapes per identity byte.
	if len(details) > 4096 && (value.Error.Code != "worker_retirement_blocked" || len(details) > 48<<10 || safeWorkerRetirementBlockers(value.Error.Details) == nil) {
		return invalidResponse(), false
	}
	result := fail(value.Error.Code, "The service refused this scoped request.", "Check the selected instance, project, worker and current access.", status)
	result.RequestID = value.RequestID
	if result.Code == "controller_message_one_way" && status == http.StatusConflict {
		result.Message = "Controller notifications are one-way."
		result.Action = "Read or acknowledge the notification normally; use a new worker-to-worker message for any follow-up. Do not reply to the Controller conversation or change sender identity."
	}

	result.Details = c.safeDetails(value.Error.Details, result.Code)
	if status == http.StatusBadRequest && result.Code == "search_too_broad" {
		result.Message = "Too many matching documents in this search page."
		result.Action = "Narrow the query or reduce the page size before retrying."
	} else if status == http.StatusConflict && result.Code == "search_cursor_changed" {
		result.Message = "Search results changed."
		result.Action = "Restart the search from the first page without a cursor."
	} else if status == http.StatusServiceUnavailable && result.Code == "search_unavailable" {
		result.Message = "Search is starting up."
		result.Action = "Try the search again in a minute."
	}
	if result.Code == "review_busy" && status != http.StatusConflict {
		result.Details = nil
	}
	if status == http.StatusBadRequest && result.Code == "invalid_file" {
		result.Message = "The file is not a picture or page a job takes. Nothing was added."
		result.Action = "Use a PNG or JPEG with sides of at most 20000 pixels, or one UTF-8 HTML page that starts with <!doctype html>, of at most 1.5 MiB."
	}
	if status == http.StatusConflict && result.Code == "review_conflict" {
		reviewConflictDiagnostic(result)
	}
	if status == http.StatusConflict {
		switch result.Code {
		case "idempotency_conflict":
			result.Message = "This idempotency key was already used for a different request."
			result.Action = "Use a new key only for a new message or other new request. To recover an uncertain result, retry the original request with the original key and binding."
		case "import_preview_mismatch":
			result.Message = "The selected content, destination or retained mapping differs from the preview."
			result.Action = "Read the current destination and obtain a fresh preview of the selected input. Inspect it before applying with a new key. Recover any earlier uncertain apply using its original request, key and binding."
		}
	}
	if status == http.StatusServiceUnavailable && result.Code == "overloaded" {
		result.Message = "The controller temporarily could not complete this request."
		result.Action = "Retry this same read after a short delay, retaining its resource ID. Report persistent failures with request_id."
		if details, ok := result.Details.(map[string]any); ok && details["reason"] == "result_wait_lifetime" {
			result.Message = "The controller ended this temporary wait during shutdown."
			result.Action = "When the controller is available, reattach the same wait with the original operation ID or CI PR/head/base pins. Interrupted waiting does not mean CI failed. Preserve the original request and any key."
		}
	}
	if result.Code == "overloaded" || result.Code == "storage_unavailable" {
		if details, ok := result.Details.(map[string]any); ok {
			switch details["reason"] {
			case "ci_watch_scope_read":
				result.Message = "The controller could not complete the CI watch's scoped authentication read."
			case "ci_watch_binding_read":
				result.Message = "The controller could not complete a fresh CI watch source-binding read."
			case "ci_watch_capacity":
				result.Message = "The controller's bounded CI watch capacity is occupied."
			case "ci_watch_observer_unavailable":
				result.Message = "The configured CI observer is unavailable."
			case "ci_watch_canceled":
				result.Message = "The CI watch request context ended at the controller; no CI result was returned."
			}
			if ciWatchRefusalReason(details["reason"]) {
				result.Action = "If still needed when the controller is available, retry this same bounded CI read with the original PR/head/base pins. This does not establish CI failure or a changed comparison. Keep request_id and reason for persistent failures."
				if details["reason"] == "ci_watch_capacity" {
					result.Action = "Let existing watches complete before starting one later bounded read with the same PR/head/base pins if still needed; avoid repeatedly rearming. No CI failure or comparison change was established."
				} else if details["reason"] == "ci_watch_canceled" {
					result.Action = "If waiting is still needed, start one new bounded CI read with the same PR/head/base pins. This does not identify who ended the request or establish CI failure."
				}
			}
		}
	}
	if result.Code == "review_inflight" && status == http.StatusConflict {
		result.Message = "This PR and channel already have a pending review request; no new request was accepted."
		result.Action = "Inspect existing work with review_operations_list (CLI: reviews operations) and retain the original request. Do not submit another key to bypass it."
		if details, ok := result.Details.(map[string]any); ok && details["operation_id"] != nil {
			result.Action = "Read and retain the operation in details.operation_id with review_operation_read (CLI: reviews operation). Cancel only with queued-only review_operation_control when cancellation is intended; issued work must follow its original recovery path. Do not submit another key to bypass it."
		}
	}
	if result.Code == "login_worker_required" {
		result.Message = "A read and write login must say which worker it acts as; nothing was changed."
		result.Action = "Name one worker with --connector-worker WORKER_ID (connector_worker_id over MCP or in a credentials update file). Use --any-worker (any_worker) only for a login that must act as every worker. When adding an existing login to a project, that choice is --worker '*' (MCP worker_ids [\"*\"])."
	}
	if status == http.StatusConflict {
		switch result.Code {
		case "review_busy":
			result.Message = "Existing review work is pending; this request was not accepted."
			result.Action = "Inspect existing work with review_operations_list (CLI: reviews operations), or read its original accepted receipt. Do not replace or cancel pending work."
			if details, ok := result.Details.(map[string]any); ok {
				id := details["selection_id"].(string)
				result.Message = "A review selection in this channel is already pending; this start was not accepted."
				result.Action = "Read the existing selection with review_selection_read selection_id=" + id + " (CLI: reviews run-read --selection-id " + id + "). Optional bounded waiting follows its original operation when available. This refusal accepted no new start; do not replace or cancel pending work."
			}
		case "external_hosted_pending":
			hint := externalHostedPendingDiagnostic()
			result.Message, result.Action = hint.Explanation, hint.NextAction
		case "review_round_capacity":
			result.Message = "No unreserved review capacity is available for this PR/channel; existing work may already occupy the remaining allocation."
			result.Action = "Use review_operations_list filtered by pull_number and channel with status: all (CLI: reviews operations --pr NUMBER --channel CHANNEL --all) to find existing queued, active or completed-unfinalized work, then read its original operation. Read review_rounds_read (CLI: reviews rounds read --pr NUMBER --channel CHANNEL) separately for configured limits and completed counts. Do not submit duplicate reviews, cancel existing work or change grants automatically."
		case "review_round_closed":
			result.Message = "This PR review channel is explicitly closed."
			result.Action = "Read review_rounds_read (CLI: reviews rounds read --pr NUMBER --channel CHANNEL) and finish any existing evidence/finding obligations. Reopening requires an authorized deliberate grant; do not retry the review request or reset taper automatically."
		case "review_round_complete":
			result.Message = "This PR review channel has reached its configured discovery stop."
			result.Action = "Read review_rounds_read (CLI: reviews rounds read --pr NUMBER --channel CHANNEL) to distinguish maximum usage from taper completion, and collect unfinished results with review_operations_list filtered by pull_number and channel with status: all (CLI: reviews operations --pr NUMBER --channel CHANNEL --all), including completed work awaiting finalization. More reviews require an authorized deliberate additional grant; changed commits do not reset earned progress."
		case "review_round_changed":
			result.Message = "This review request is bound to a different round allocation."
			result.Action = "Read the original review operation and current review_rounds_read controls (CLI: reviews rounds read --pr NUMBER --channel CHANNEL). Preserve the original identity and resolve its actual stop before requesting replacement work; do not duplicate active reviews or reset taper."
		case "worker_retirement_blocked":
			result.Message = "The worker still owns unfinished jobs or pending notes."
			result.Action = "Read workers retirement WORKER_ID (MCP worker_retirement_read). Finish or reassign jobs and resolve or reassign pending notes before retrying retirement."
		case "approved_work_left":
			result.Message = "This job still has work the user approved, so it can't finish. Nothing was changed."
			result.Action = "Read approved_work on the job (job_read, CLI: jobs read) and finish that work. If it is already done, or the user no longer wants it, empty approved_work in the edit that finishes the job. If you are only checking the result, ask the builder about it; don't empty the field just to get the check through."
		case "closing_incomplete":
			result.Message = "A job can't finish without its result and a pick for the What changed page. Nothing was changed."
			result.Action = "Send whichever is missing together with status completed: result with delivered (CLI: --result), and what_changed with size big (with title and body), small (with a title) or none (nothing to see) (CLI: --change-size). If the job needs_check, send both without the status. If you are its checker and what_changed is missing, ask the builder what it should say and send it in the same call as your check. If the work won't be done, send only dropped with a reason: redundant, replaced (with replaced_by), not_worth_it, not_needed or other (with note) (CLI: --drop). If your tool refuses these fields, its copy of the tool list is old: send the same job_update through the batch tool."
		case "change_size_required":
			result.Message = "A new What changed entry has to say how big it is. Nothing was changed."
			result.Action = "Add size to what_changed (CLI: --change-size): big if people will use or notice it, small for a one-liner under Smaller changes. If there is nothing to see, send size none without a title."
		case "change_body_required":
			result.Message = "A big change is shown in full, so it needs a body. Nothing was changed."
			result.Action = "Say what is different for people in what_changed.body (CLI: --what-changed-detail), or make it small."
		case "change_listed":
			result.Message = "This job has entries on What changed, so it can't be dropped. Nothing was changed."
			result.Action = "Close it as done with a result. If the entries are wrong, withdraw them first with what_changed size none, then drop the job."
		case "job_closed":
			result.Message = "This job is already closed. Nothing was changed."
			result.Action = "Read the job to see how it closed. To close it another way, reopen it first with status active."
		case "job_dropped":
			result.Message = "This job was dropped, so it can't be listed on What changed."
			result.Action = "If the work was done after all, reopen the job with status active and close it as done."
		case "replacement_not_found":
			result.Message = "dropped.replaced_by isn't a job in this project. Nothing was changed."
			result.Action = "Send the ID of the job that takes over (jobs_list, CLI: jobs list), or pick another reason."
		case "check_required":
			result.Message = "This job needs a check before it can finish. Nothing was changed."
			result.Action = "Record the result without completing the job, then ask a chat that didn't build it to compare it with done_when and record check with job_update. If the check no longer makes sense, set needs_check false with a check_off_reason."
		case "result_required":
			result.Message = "This job needs a check, and has no result to check yet. Nothing was changed."
			result.Action = "The builder records result first with job_update. Then a chat that didn't build it records check in a separate edit."
		case "check_off_reason_required":
			result.Message = "Switching a job's check off needs a reason. Nothing was changed."
			result.Action = "Send needs_check false together with check_off_reason (CLI: --check-off-reason). The reason stays in the job's history."
		case "done_when_required":
			result.Message = "A job that needs a check has to say when it is done. Nothing was changed."
			result.Action = "Write done_when in the same edit as needs_check, or leave it as it was."
		case "check_not_needed":
			result.Message = "This job doesn't ask for a check, so none was recorded."
			result.Action = "Complete the job with its result. If it should be checked, set needs_check first."
		case "job_checked":
			result.Message = "This job finished with a check, so what was checked can't change."
			result.Action = "If the work isn't done after all, reopen the job with status active. That clears its result and check."
		case "question_unsettled":
			result.Message = "This job has a question to the user that isn't settled, so it can't finish. Nothing was changed."
			result.Action = "Read the job's questions (job_read, CLI: jobs read). With job_question_update, accept the answer, or withdraw the question with a reason."
		case "job_completed":
			result.Message = "This job is finished, so nothing was changed."
			result.Action = "Reopen the job with status active first, if it isn't done after all."
		case "file_unavailable":
			result.Message = "A file in files is not on this job, or belongs to another question. Nothing was asked."
			result.Action = "Read the job's files (job_read, CLI: jobs read), or add the file to this job again with job_file_add (CLI: jobs file-add)."
		case "file_in_question":
			result.Message = "This file belongs to a question that isn't settled, so it stays."
			result.Action = "Settle or withdraw the question first with job_question_update (CLI: jobs question)."
		case "too_many_files":
			result.Message = "This job already has twelve files. Nothing was added."
			result.Action = "Remove one nobody needs with job_file_remove (CLI: jobs file-remove)."
		case "project_files_full":
			result.Message = "This project's files already take 64 MiB. Nothing was added."
			result.Action = "Remove files nobody needs from its jobs with job_file_remove (CLI: jobs file-remove). Files of finished jobs go by themselves after thirty days."
		case "last_operator":
			result.Message = "This worker is the only one that receives instance health alerts."
			result.Action = "Ask a manager of the operations home project to set another operator (settings.health.operators) before retiring it."
		case "subagent_fix_sha_mismatch":
			result.Message = "A fix's expected_sha does not match that finding's recorded fix SHA; nothing was changed."
			result.Action = "Set expected_sha to the finding's current fix_sha from review_subagent_read (CLI: reviews subagent-read): empty for its first fix, the earlier fix_sha when replacing one. It is never the new fix_sha. Retry with the current run revision and a new idempotency key."
		case "subagent_fix_unaccepted":
			result.Message = "A fix names a finding that is not accepted; nothing was changed."
			result.Action = "Accept the finding first (a decision with disposition accepted, in the same update or an earlier one), then record its fix with the current run revision and a new idempotency key."
		case "project_archived":
			result.Message = "This project is archived and read-only."
			result.Action = "A project manager can restore it with projects restore (MCP project_restore); reads still work."
		case "credential_already_granted":
			result.Message = "This credential already has access to the project."
			result.Action = "Change its permissions with credentials update (MCP project_credential_update), or its connector workers with the worker-list replacement."
		case "coordinator_required":
			result.Message = "Only this project's coordinator can pass a PR whose CI can't be read. Nothing was changed."
			result.Action = "Ask the coordinator (inbox_send to coordinator) to check the PR's CI on GitHub and pass it with review_ci_pass."
		case "ci_pass_head_changed":
			result.Message = "The PR has a different commit now, so nothing was passed."
			result.Action = "Check the required checks of the PR's current commit on GitHub, then pass that head_sha with a new idempotency key."
		case "record_fix_forbidden":
			result.Message = "Only this project's coordinator or someone who manages the project can put an unreadable review record right. Nothing was changed."
			result.Action = "The coordinator gets a message about it by itself. You don't need to do anything."
		case "record_hold_changed":
			result.Message = "The record has changed or was already put right, so nothing was done."
			result.Action = "Read review_record_holds again. If it still lists the problem, use its new token with a new idempotency key."
		case "review_still_running":
			result.Message = "This review is still running, so it can't be treated as ended."
			result.Action = "Wait: it ends by itself."
		case "review_settings_lost":
			result.Message = "No earlier review settings of this project can be read, so nothing was changed."
			result.Action = "Set reviews up again with review_execution_configure, and the required channels with setting_set."
		case "ci_pass_ended":
			result.Message = "This pass has ended: FireController has read this commit's CI as failed since. Nothing was passed."
			result.Action = "Check the required checks on GitHub again. If they all pass now and the CI still can't be read, pass the commit with a new idempotency key."
		case "ci_pass_failed_checks":
			result.Message = "FireController read this commit's CI and a required check failed, so it can't be passed."
			result.Action = "Fix the failing check or rerun it. review_ci_pass is only for CI that can't be read."
		case "last_manager":
			result.Message = "This is the project's last personal login that can manage it, so nothing was changed."
			result.Action = "Give another personal login manage first with credentials update or credentials add (MCP project_credential_update, project_credential_add), then try again."
		case "project_is_operations_home":
			result.Message = "This project receives instance health alerts."
			result.Action = "Ask the instance administrator to choose another operations home before deleting it."
		case "repository_already_configured":
			result.Message = "This repository already belongs to a project."
			result.Action = "Ask that project's manager to add your credential (credentials add), or have them delete the project first to reuse the repository. An archived project keeps its repository."
		case "no_role_holder":
			result.Message = "That role has no active holder in this project, so nothing was sent."
			result.Action = "List roles with roles list (MCP project_roles_list). Address a worker directly, or set the role with roles set (MCP project_role_set) first."
		case "person_not_on_project":
			result.Message = "That person can't change this project, so nobody would see it. Nothing was changed."
			result.Action = "List who is on the project with people_list (CLI: roles people) and name one of them. A question can also go to everyone. To move an existing one, use job_question_update with action send_to (CLI: jobs question --send-to)."
		case "person_unclear":
			result.Message = "More than one person has that name, so nothing was changed."
			result.Action = "List who is on the project with people_list (CLI: roles people) and give the ID of the one you mean."
		case "messages_waiting":
			result.Message = "A person's message on this job has not been answered, and nobody would get it once the job is finished. Nothing was changed."
			result.Action = "Give the job to an agent who can answer it, or set the project's coordinator role with roles set (MCP project_role_set), then finish the job."
		case "job_unassigned":
			result.Message = "That job has no assignee, so nothing was sent."
			result.Action = "Read the job (jobs read) and address a worker or role:NAME instead, or assign the job first."
		case "role_revision_conflict":
			result.Message = "The role changed since the selected revision."
			result.Action = "Read it with roles list (MCP project_roles_list) and retry with its current revision and a new idempotency key if the move is still intended."
		case "role_limit":
			result.Message = "This project already has the maximum of 64 role names. Vacating a role does not free its name."
			result.Action = "Reuse an existing role name (roles list, then roles set NAME)."
		case "question_requires_resolution":
			result.Message = "This message is a question, so it can't just be acknowledged."
			result.Action = "Reply to it with inbox_send and reply_to_message_id, or acknowledge it with a close_reason if it no longer matters."
		case "worker_retired":
			result.Message = "This worker is retired."
			result.Action = "Select an active worker for new assignments or messages; retained historical records remain readable."
		case "reviews_ci_unavailable":
			result.Message = "No completed retained source observation with CI is available for this PR."
			result.Action = "For current CI checking, use wait_for_ci (CLI: reviews ci-wait) with the current PR/head/base pins; it returns required-check details using the final merge branch's gate without a separate source refresh. ci-assess only reads retained selected-base CI. If that assessment is intended, collect an already-pending CI-enabled refresh with review_source_refresh_read (CLI: reviews source-operation), or request review_source_refresh with include_ci:true (CLI: reviews source-refresh --ci) and current configuration/head, then assess after it completes. This read did not contact GitHub or start a review; credentials need no change."
		case "reviews_source_unavailable":
			result.Message = "No completed stored source observation is available for this PR."
			result.Action = "Collect any already-pending original refresh with review_source_refresh_read (CLI: reviews source-operation). Otherwise request review_source_refresh (CLI: reviews source-refresh) using the current configuration/head, then collect its result. Reassess after the refresh completes. Assessment only reads stored data; it does not refresh GitHub or start a review. Do not change credentials or submit duplicate refreshes."
		case "revision_conflict", "checklist_revision_conflict", "job_workstream_revision_conflict", "note_revision_conflict", "primary_job_revision_conflict", "project_presentation_revision_conflict", "publication_revision_conflict", "review_attempt_revision_conflict", "review_round_revision_conflict", "summary_revision_conflict", "worker_pause_revision_conflict", "review_configuration_revision_conflict", "role_brief_revision_conflict":
			result.Message = "The record changed since the selected revision."
			result.Action = "Read the current record, preserve concurrent edits, and reapply only the intended change with its current revision and a new idempotency key."
		}
	}
	switch {
	case status == http.StatusNotFound && (result.Code == "not_found" || result.Code == "job_not_found" || result.Code == "note_not_found"):
		result.Message = "The selected resource does not exist in this project."
		result.Action = "Check the ID and the selected project; list the resources to find the current ID."
	case status == http.StatusConflict && result.Code == "primary_job_assignment_conflict":
		result.Message = "That job is not assigned to the selected worker."
		result.Action = "Pick a job assigned to the worker (jobs assigned), or reassign the job first."
	case status == http.StatusBadRequest && result.Code == "validation_failed":
		result.Message = "A value in this request isn't allowed. Nothing was changed."
		result.Action = "Check each ID, name and field against the tool's description. Access and credentials need no change."
	case status == http.StatusBadRequest && result.Code == "empty_edit":
		result.Message = "The edit changed no fields."
		result.Action = "Supply at least one field to change."
	case status == http.StatusBadRequest && result.Code == "invalid_job_blocker":
		result.Message = "The blocked-by list is invalid."
		result.Action = "List at most 20 other existing job IDs in this project, without the job itself or a cycle."
	case status == http.StatusGone && result.Code == "job_append_retired":
		result.Message = "The old job append operation is retired."
		result.Action = "Record new progress with jobs update (MCP job_update)."
	}
	if result.Code == "confirmation_mismatch" {
		result.Message = "The confirmation did not match the project's handle."
		result.Action = "Read the handle with projects list (MCP project_list) and pass exactly that handle to confirm deletion."
	}
	if result.Code == "review_configuration_revision_conflict" {
		result.Message = "The review execution configuration changed since the supplied revision."
		result.Action = "Read review_execution_read (CLI: reviews execution), verify the current configuration, then submit the intended request using its current revision and a new idempotency key. No work was queued by this refusal; do not change credentials."
	}
	if result.Code == "reviews_readiness_unavailable" {
		result.Message = "No completed source refresh with readiness is available for this PR."
		result.Action = "Read the last source-refresh operation. If held, resolve its reason first; then refresh the current comparison with include_readiness and assess the completed result. Do not change credentials after a successful identity check."
	}
	if result.Code == "review_result_unsettled" {
		result.Message = "The complete captured result awaits settlement of its original review attempt."
		result.Action = "Read the original review operation and retained evidence. Resolve its local settlement hold before retrying finalization; contact the controller owner if it persists. Do not rerun the provider review or change credentials."
	}
	if result.Code == "instance_mismatch" {
		result.Message = "The service instance does not match the selected profile."
		result.Action = "Verify the service and explicitly update the private profile if its identity changed."
	}
	return result, true
}

func safeCode(value string) bool {
	if len(value) < 1 || len(value) > 64 {
		return false
	}
	for i, r := range value {
		if r >= 'a' && r <= 'z' || i > 0 && (r >= '0' && r <= '9' || r == '_') {
			continue
		}
		return false
	}
	return true
}
func (c *Client) sensitive(value string) bool {
	return strings.Contains(value, c.token) || c.credentialFile != "" && strings.Contains(value, c.credentialFile)
}
func (c *Client) safeDetails(value any, code string) any {
	if code == "review_busy" {
		object, ok := value.(map[string]any)
		if !ok || len(object) != 3 {
			return nil
		}
		id, idOK := object["selection_id"].(string)
		channel, channelOK := object["channel"].(string)
		state, stateOK := object["state"].(string)
		if !idOK || ValidateReviewRunSelectionID(id) != nil || c.sensitive(id) || !channelOK || !oneReviewOf(channel, "cli", "hosted") || !stateOK || !oneReviewOf(state, "queued", "selecting") {
			return nil
		}
		return map[string]any{"selection_id": id, "channel": channel, "state": state}
	}
	if code == "external_hosted_pending" {
		return safeExternalHostedPendingDetails(value)
	}
	if code == "worker_retirement_blocked" {
		return safeWorkerRetirementBlockers(value)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	result := make(map[string]any)
	if code == "credential_permissions_changed" {
		for key, item := range safeCredentialPermissionDetails(object) {
			result[key] = item
		}
	}
	if code == "review_conflict" {
		for key, item := range safeReviewConflictDetails(object) {
			result[key] = item
		}
	}
	for key, item := range object {
		switch key {
		case "reason":
			if reason, ok := item.(string); ok && (code == "overloaded" && reason == "result_wait_lifetime" || (code == "overloaded" || code == "storage_unavailable") && ciWatchRefusalReason(reason) || code == "actions_diagnostic_unavailable" && actionsDiagnosticRefusalReason(reason)) {
				result[key] = reason
			}
		case "operation_id":
			if id, ok := item.(string); ok && (code == "review_queue_operation_pending" || code == "review_inflight") && ValidateReviewOperationID(id) == nil && !c.sensitive(id) {
				result[key] = id
			}
		case "current_revision":
			if n, ok := item.(float64); ok && (n >= 1 || n == 0 && (code == "primary_job_revision_conflict" || code == "checklist_revision_conflict" || code == "worker_pause_revision_conflict" || code == "job_workstream_revision_conflict" || code == "project_presentation_revision_conflict")) && n == float64(int64(n)) && n < 1<<53 {
				result[key] = int64(n)
			}
		case "project_id":
			if id, ok := item.(string); ok && validID(id) && !c.sensitive(id) {
				result[key] = id
			}
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// Required DTO fields cannot silently become zero values. Optional cursor and
// reply fields carry omitempty tags; all JSON validation stays bounded upstream.

// Only static CI-watch refusal stages cross this diagnostic boundary.
func ciWatchRefusalReason(value any) bool {
	switch value {
	case "ci_watch_scope_read", "ci_watch_binding_read", "ci_watch_capacity", "ci_watch_observer_unavailable", "ci_watch_canceled":
		return true
	}
	return false
}
