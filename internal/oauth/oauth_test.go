package oauth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	origin     = "https://fc.test"
	humanToken = "synthetic-human-browser-token"
	verifier   = "synthetic-verifier-0123456789-abcdefghijklmnopqrstuvwxyz"
)

func digestHex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

type fixture struct {
	t      *testing.T
	store  *core.Store
	mux    *http.ServeMux
	cookie *http.Cookie
}

// The human manages "managed" and only reads "readable"; both have workers.
// Additional ordinary fixture rows, if supplied, precede browser sign-in.
func newFixture(t *testing.T, extra ...string) *fixture {
	t.Helper()
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.EnsureOAuthSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, statement := range append([]string{
		`INSERT INTO projects VALUES('managed','Managed',1,'synthetic/managed'),('readable','Readable',2,'synthetic/readable')`,
		`INSERT INTO workers VALUES('managed','agent','Agent'),('readable','agent','Agent')`,
		`INSERT INTO credentials VALUES('human','human-principal','` + digestHex(humanToken) + `',0,0)`,
		`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES('human','managed',1,1,1),('human','readable',1,0,0)`,
	}, extra...) {
		if _, err := store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	login := httptest.NewRequest(http.MethodPost, origin+"/api/v1/projects/managed/browser-session", nil)
	login.SetPathValue("project_id", "managed")
	login.Header.Set("Authorization", "Bearer "+humanToken)
	login.Header.Set("X-FC-Instance", store.InstanceID())
	_, cookie, err := store.CreateBrowserSessionWithOptions(login, strings.Repeat("a", 32), true, true)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	New(store, origin).Register(mux)
	return &fixture{t: t, store: store, mux: mux, cookie: cookie}
}

func (f *fixture) do(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("status %d body %q: %v", w.Code, w.Body.String(), err)
	}
	return out
}

func (f *fixture) register(body string) map[string]any {
	f.t.Helper()
	w := f.do(httptest.NewRequest(http.MethodPost, origin+"/oauth/register", strings.NewReader(body)))
	if w.Code != http.StatusCreated {
		f.t.Fatalf("register: %d %s", w.Code, w.Body.String())
	}
	return decode(f.t, w)
}

func challenge() string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func authorizeQuery(client string, overrides map[string]string) string {
	q := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {"https://client.test/cb"},
		"code_challenge": {challenge()}, "code_challenge_method": {"S256"}, "state": {"xyz"}, "resource": {origin + "/mcp"}}
	for k, v := range overrides {
		if v == "" {
			q.Del(k)
		} else {
			q.Set(k, v)
		}
	}
	return q.Encode()
}

func (f *fixture) consentContext(query string) string {
	r := httptest.NewRequest(http.MethodGet, origin+"/api/v1/oauth/authorization?"+query, nil)
	r.AddCookie(f.cookie)
	w := f.do(r)
	if w.Code != http.StatusOK {
		return ""
	}
	value, _ := decode(f.t, w)["consent_context"].(string)
	return value
}

func (f *fixture) decide(query, decision, projects string, withCookie bool) *httptest.ResponseRecorder {
	var consent string
	if withCookie {
		consent = f.consentContext(query)
	}
	return f.decideWithConsent(query, decision, projects, consent, withCookie)
}

func (f *fixture) decideWithConsent(query, decision, projects, consent string, withCookie bool) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"request": query, "decision": decision, "projects": json.RawMessage(projects), "consent_context": consent})
	r := httptest.NewRequest(http.MethodPost, origin+"/api/v1/oauth/authorization", strings.NewReader(string(body)))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	if withCookie {
		r.AddCookie(f.cookie)
	}
	return f.do(r)
}

func (f *fixture) token(form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, origin+"/oauth/token", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return f.do(r)
}

func redirectParams(t *testing.T, w *httptest.ResponseRecorder) url.Values {
	t.Helper()
	target, ok := decode(t, w)["redirect_to"].(string)
	if w.Code != 200 || !ok {
		t.Fatalf("decision: %d %s", w.Code, w.Body.String())
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Host != "client.test" || u.Path != "/cb" {
		t.Fatalf("redirect %q", target)
	}
	return u.Query()
}

func connector(f *fixture, access, project, worker string) (core.ConnectorAccess, error) {
	r := httptest.NewRequest(http.MethodPost, origin+"/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+access)
	access2, _, err := f.store.AuthenticateConnector(r)
	if err != nil {
		return access2, err
	}
	native := httptest.NewRequest(http.MethodGet, origin+"/api/v1/projects/"+project, nil)
	native.SetPathValue("project_id", project)
	native.Header.Set("Authorization", "Bearer "+access)
	native.Header.Set("X-FC-Worker", worker)
	_, err = f.store.Scope(native, "write")
	return access2, err
}

func TestMetadataAdvertisesTheMCPResourceAndPKCE(t *testing.T) {
	f := newFixture(t)
	resource := decode(t, f.do(httptest.NewRequest(http.MethodGet, origin+"/.well-known/oauth-protected-resource/mcp", nil)))
	if resource["resource"] != origin+"/mcp" || resource["authorization_servers"].([]any)[0] != origin {
		t.Fatalf("protected resource metadata %v", resource)
	}
	server := decode(t, f.do(httptest.NewRequest(http.MethodGet, origin+"/.well-known/oauth-authorization-server", nil)))
	if server["issuer"] != origin || server["code_challenge_methods_supported"].([]any)[0] != "S256" || server["registration_endpoint"] != origin+"/oauth/register" {
		t.Fatalf("authorization server metadata %v", server)
	}
	if w := f.do(httptest.NewRequest(http.MethodGet, "https://other.test/.well-known/oauth-authorization-server", nil)); w.Code != http.StatusNotFound {
		t.Fatalf("foreign host served metadata: %d", w.Code)
	}
}

func TestRegistrationRefusesUnsafeRedirects(t *testing.T) {
	f := newFixture(t)
	for _, uri := range []string{"javascript:alert(1)", "http://client.test/cb", "https://client.test/cb#frag", "https://user:pw@client.test/cb", "data:text/html,x"} {
		body, _ := json.Marshal(map[string]any{"redirect_uris": []string{uri}, "token_endpoint_auth_method": "none"})
		if w := f.do(httptest.NewRequest(http.MethodPost, origin+"/oauth/register", strings.NewReader(string(body)))); w.Code != 400 {
			t.Fatalf("%s registered: %d", uri, w.Code)
		}
	}
	for _, uri := range []string{"http://127.0.0.1:5555/callback", "http://localhost/cb", "cursor://anysphere.cursor-mcp/oauth/callback"} {
		f.register(`{"redirect_uris":["` + uri + `"],"token_endpoint_auth_method":"none"}`)
	}
	if !matchRedirect([]string{"http://127.0.0.1:5555/callback"}, "http://127.0.0.1:6000/callback") || matchRedirect([]string{"https://client.test/cb"}, "https://client.test/cb2") {
		t.Fatal("redirect matching is wrong")
	}
}

func TestAuthorizationCodeRecoversAfterWriterAdmissionWait(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Local fixture"}`)["client_id"].(string)
	query := authorizeQuery(client, nil)
	selection := `[{"project_id":"managed","worker_id":"agent","access":"read"}]`
	params := redirectParams(t, f.decide(query, "approve", selection, true))
	code := params.Get("code")
	if code == "" {
		t.Fatal("ordinary consent did not issue a code")
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client},
		"redirect_uri": {"https://client.test/cb"}, "code_verifier": {verifier},
	}

	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	go func() {
		done <- f.store.BackgroundWrite(t.Context(), func(context.Context, *sql.Tx) error {
			close(entered)
			// Hold admission, not an application mutation. Release after the other
			// caller's normal admission budget finishes, even if this empty write's
			// own deadline has elapsed.
			<-release
			return nil
		})
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatal("local fixture did not enter writer admission")
	case <-time.After(5 * time.Second):
		t.Fatal("local writer did not start")
	}

	waited := f.token(form)
	if waited.Code != http.StatusServiceUnavailable || decode(t, waited)["error"] != "temporarily_unavailable" {
		t.Fatalf("token request did not report a temporary writer wait: %d", waited.Code)
	}
	close(release)
	released = true
	<-done

	countGrants := func() int {
		t.Helper()
		var count int
		if err := f.store.DB().QueryRow("SELECT count(*) FROM oauth_grants WHERE client_id=?", client).Scan(&count); err != nil {
			t.Fatal("could not read local grant count")
		}
		return count
	}
	if countGrants() != 0 {
		t.Fatal("writer admission wait issued a grant")
	}
	issued := f.token(form)
	if issued.Code != http.StatusOK || decode(t, issued)["token_type"] != "Bearer" || countGrants() != 1 {
		t.Fatalf("retry did not issue exactly one grant: %d", issued.Code)
	}
}

func TestConsentRequiresFreshReviewAfterOrdinarySignIn(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Consent fixture"}`)["client_id"].(string)
	query := authorizeQuery(client, nil)
	original := f.consentContext(query)
	if len(original) != 43 {
		t.Fatal("consent view did not carry a bounded witness")
	}
	login := httptest.NewRequest(http.MethodPost, origin+"/api/v1/projects/managed/browser-session", nil)
	login.SetPathValue("project_id", "managed")
	login.Header.Set("Authorization", "Bearer "+humanToken)
	login.Header.Set("X-FC-Instance", f.store.InstanceID())
	_, cookie, err := f.store.CreateBrowserSessionWithOptions(login, strings.Repeat("b", 32), true, true)
	if err != nil {
		t.Fatal(err)
	}
	f.cookie = cookie
	selection := `[{"project_id":"managed","worker_id":"agent","access":"read"}]`
	w := f.decideWithConsent(query, "approve", selection, original, true)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "oauth_consent_changed") {
		t.Fatalf("old form did not request fresh confirmation: %d", w.Code)
	}
	fresh := f.consentContext(query)
	if len(fresh) != 43 || fresh == original {
		t.Fatal("fresh view did not bind the new browser sign-in")
	}
	if code := redirectParams(t, f.decideWithConsent(query, "approve", selection, fresh, true)).Get("code"); code == "" {
		t.Fatal("freshly reviewed consent did not issue a code")
	}
}

func TestAuthorizationCodeFlowIssuesAWorkerBoundConnector(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Synthetic"}`)["client_id"].(string)
	query := authorizeQuery(client, nil)

	// Consent needs the browser sign-in and lists only managed projects.
	anonymous := httptest.NewRequest(http.MethodGet, origin+"/api/v1/oauth/authorization?"+query, nil)
	if w := f.do(anonymous); w.Code != http.StatusUnauthorized {
		t.Fatalf("consent without sign-in: %d", w.Code)
	}
	describe := httptest.NewRequest(http.MethodGet, origin+"/api/v1/oauth/authorization?"+query, nil)
	describe.AddCookie(f.cookie)
	view := decode(t, f.do(describe))
	projects := view["projects"].([]any)
	if view["client_name"] != "Synthetic" || view["redirect_host"] != "client.test" || len(projects) != 1 || projects[0].(map[string]any)["id"] != "managed" {
		t.Fatalf("consent view %v", view)
	}

	selection := `[{"project_id":"managed","worker_id":"agent","access":"write"}]`
	if w := f.decide(query, "approve", selection, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("approval without sign-in: %d", w.Code)
	}
	if w := f.decide(query, "approve", `[{"project_id":"readable","worker_id":"agent","access":"read"}]`, true); w.Code != 400 {
		t.Fatalf("unmanaged project approved: %d", w.Code)
	}
	params := redirectParams(t, f.decide(query, "approve", selection, true))
	code := params.Get("code")
	if code == "" || params.Get("state") != "xyz" || params.Get("iss") != origin {
		t.Fatalf("approval redirect %v", params)
	}

	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "redirect_uri": {"https://client.test/cb"}, "code_verifier": {verifier}, "resource": {origin + "/mcp"}}
	w := f.token(form)
	if w.Code != 200 {
		t.Fatalf("token: %d %s", w.Code, w.Body.String())
	}
	tokens := decode(t, w)
	access, refresh := tokens["access_token"].(string), tokens["refresh_token"].(string)
	if !strings.HasPrefix(access, core.OAuthAccessPrefix) || tokens["token_type"] != "Bearer" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("token response %v", tokens)
	}
	if again := f.token(form); again.Code != 400 || decode(t, again)["error"] != "invalid_grant" {
		t.Fatalf("code replay: %d", again.Code)
	}

	bound, err := connector(f, access, "managed", "agent")
	if err != nil || len(bound.Bindings) != 1 || bound.Bindings[0].ProjectID != "managed" || bound.Bindings[0].WorkerID != "agent" {
		t.Fatalf("connector access %v %v", bound, err)
	}
	if _, err := connector(f, access, "readable", "agent"); err == nil {
		t.Fatal("token reached an ungranted project")
	}

	refreshed := f.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {client}})
	if refreshed.Code != 200 {
		t.Fatalf("refresh: %d %s", refreshed.Code, refreshed.Body.String())
	}
	next := decode(t, refreshed)
	if next["refresh_token"] == refresh {
		t.Fatal("refresh token was not rotated")
	}
	if _, err := connector(f, next["access_token"].(string), "managed", "agent"); err != nil {
		t.Fatalf("refreshed access: %v", err)
	}
	other := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none"}`)["client_id"].(string)
	if w := f.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {next["refresh_token"].(string)}, "client_id": {other}}); w.Code != 400 {
		t.Fatalf("another client used the refresh token: %d", w.Code)
	}

	// Revoking the refresh token ends the grant and its connector credential.
	revoke := httptest.NewRequest(http.MethodPost, origin+"/oauth/revoke", strings.NewReader(url.Values{"token": {next["refresh_token"].(string)}, "client_id": {client}}.Encode()))
	revoke.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if w := f.do(revoke); w.Code != 200 {
		t.Fatalf("revoke: %d", w.Code)
	}
	if _, err := connector(f, next["access_token"].(string), "managed", "agent"); err == nil {
		t.Fatal("access survived revocation")
	}
	var revoked bool
	if err := f.store.DB().QueryRow(`SELECT c.revoked FROM credentials c JOIN oauth_grants g ON g.credential_id=c.id`).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("credential not revoked: %v", err)
	}
}

func TestAuthorizationCodeRequiresAnActiveWorkerAcrossSelectedProjects(t *testing.T) {
	f := newFixture(t,
		"INSERT INTO projects VALUES('empty','Empty',3,'synthetic/empty')",
		"INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES('human','empty',1,1,1)",
	)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none"}`)["client_id"].(string)
	exchange := func(selection string) *httptest.ResponseRecorder {
		t.Helper()
		code := redirectParams(t, f.decide(authorizeQuery(client, nil), "approve", selection, true)).Get("code")
		if code == "" {
			t.Fatal("ordinary consent did not produce an authorization code")
		}
		return f.token(url.Values{"grant_type": {"authorization_code"}, "code": {code},
			"client_id": {client}, "redirect_uri": {"https://client.test/cb"}, "code_verifier": {verifier}})
	}
	const empty = `{"project_id":"empty","worker_id":"*","access":"write"}`
	refused := exchange("[" + empty + "]")
	response := decode(t, refused)
	if refused.Code != http.StatusBadRequest || response["error"] != "invalid_grant" ||
		response["access_token"] != nil || response["refresh_token"] != nil {
		t.Fatalf("workerless consent should not return a token pair, got status %d", refused.Code)
	}
	var retained int
	if err := f.store.DB().QueryRow(`SELECT (SELECT count(*) FROM oauth_grants) +
		(SELECT count(*) FROM connector_credentials)`).Scan(&retained); err != nil || retained != 0 {
		t.Fatalf("workerless issuance retained authorization rows: %d (%v)", retained, err)
	}

	mixed := exchange("[" + empty + `,{"project_id":"managed","worker_id":"agent","access":"write"}]`)
	if mixed.Code != http.StatusOK {
		t.Fatalf("mixed selection with a usable worker did not issue: %d", mixed.Code)
	}
	access := decode(t, mixed)["access_token"].(string)
	if current, err := connector(f, access, "managed", "agent"); err != nil ||
		len(current.Bindings) != 1 || current.Bindings[0].ProjectID != "managed" {
		t.Fatal("mixed consent did not expose its active binding")
	}
	if _, err := f.store.DB().Exec("INSERT INTO workers VALUES('empty','later_agent','Later worker')"); err != nil {
		t.Fatal(err)
	}
	if current, err := connector(f, access, "empty", "later_agent"); err != nil || len(current.Bindings) != 2 {
		t.Fatal("the same token did not retain its dynamic wildcard")
	}
}

func TestRefreshRetainsEligibleWorkerAtAdvertisedResource(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none"}`)["client_id"].(string)
	selection := `[{"project_id":"managed","worker_id":"agent","access":"read"}]`
	code := redirectParams(t, f.decide(authorizeQuery(client, nil), "approve", selection, true)).Get("code")
	w := f.token(url.Values{"grant_type": {"authorization_code"}, "code": {code},
		"client_id": {client}, "redirect_uri": {"https://client.test/cb"}, "code_verifier": {verifier}, "resource": {origin + "/mcp"}})
	if w.Code != http.StatusOK {
		t.Fatal("ordinary code exchange failed", w.Code)
	}
	old := decode(t, w)["refresh_token"].(string)
	w = f.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {old}, "client_id": {client}, "resource": {origin + "/mcp"}})
	if w.Code != http.StatusOK {
		t.Fatal("ordinary refresh failed", w.Code)
	}
	next := decode(t, w)
	if next["refresh_token"] == old {
		t.Fatal("refresh token did not rotate")
	}
	request := httptest.NewRequest(http.MethodPost, origin+"/mcp", nil)
	request.Header.Set("Authorization", "Bearer "+next["access_token"].(string))
	access, _, err := f.store.AuthenticateConnector(request)
	if err != nil || len(access.Bindings) != 1 || access.Bindings[0].ProjectID != "managed" || access.Bindings[0].WorkerID != "agent" {
		t.Fatal("ordinary rotated access did not retain the eligible worker")
	}
}

func TestRefreshScopeKeepsOriginalGrant(t *testing.T) {
	for _, scope := range []string{"", scopeName} {
		if !validRefreshScope(scope) {
			t.Errorf("validRefreshScope(%q) = false", scope)
		}
	}
}

func TestRefreshRecoveryReturnsTheSameLivePairWithoutChangingExpiry(t *testing.T) {
	synctest.Test(t, testRefreshRecoveryReturnsTheSameLivePairWithoutChangingExpiry)
}

func testRefreshRecoveryReturnsTheSameLivePairWithoutChangingExpiry(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Synthetic refresh recovery"}`)["client_id"].(string)
	query := authorizeQuery(client, nil)
	selection := `[{"project_id":"managed","worker_id":"agent","access":"write"}]`
	code := redirectParams(t, f.decide(query, "approve", selection, true)).Get("code")
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "redirect_uri": {"https://client.test/cb"}, "code_verifier": {verifier}}
	response := f.token(form)
	if response.Code != http.StatusOK {
		t.Fatalf("consented exchange failed: %d", response.Code)
	}
	initial := decode(t, response)
	refreshForm := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {initial["refresh_token"].(string)}, "client_id": {client}}
	response = f.token(refreshForm)
	if response.Code != http.StatusOK {
		t.Fatalf("ordinary rotation failed: %d", response.Code)
	}
	next := decode(t, response)
	for _, pair := range []map[string]any{initial, next} {
		refresh, ok := pair["refresh_token"].(string)
		if !ok || !strings.HasPrefix(refresh, core.OAuthRefreshPrefix+"v1_") || len(refresh) > 128 {
			t.Fatal("ordinary issuance did not return a bounded family refresh token")
		}
	}
	if initial["refresh_token"] == next["refresh_token"] || initial["access_token"] == next["access_token"] {
		t.Fatal("ordinary rotation did not change both tokens")
	}
	type lifecycle struct {
		rotated, expires, used, earliestAccess, latestAccess string
		accessCount                                          int
	}
	read := func() lifecycle {
		t.Helper()
		var state lifecycle
		const sql = `SELECT g.rotated_at,g.refresh_expires_at,g.last_used_at,min(a.expires_at),max(a.expires_at),count(a.token_sha256)
			FROM oauth_grants g JOIN oauth_access_tokens a ON a.grant_id=g.id WHERE g.client_id=?
			GROUP BY g.id`
		if err := f.store.DB().QueryRowContext(t.Context(), sql, client).Scan(&state.rotated, &state.expires, &state.used, &state.earliestAccess, &state.latestAccess, &state.accessCount); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := read()
	accessExpiry, err := time.Parse(time.RFC3339Nano, before.latestAccess)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		time.Sleep(time.Second)
		wantRemaining := float64(int(time.Until(accessExpiry) / time.Second))
		response = f.token(refreshForm)
		if response.Code != http.StatusOK {
			t.Fatalf("ordinary refresh recovery failed: %d", response.Code)
		}
		got := decode(t, response)
		remaining, ok := got["expires_in"].(float64)
		if got["refresh_token"] != next["refresh_token"] || got["access_token"] != next["access_token"] || !ok || remaining != wantRemaining || remaining >= next["expires_in"].(float64) {
			t.Fatal("recovery did not return the same token pair with its remaining lifetime")
		}
		if read() != before {
			t.Fatal("recovery rewrote the retained rotation or its expiry")
		}
	}
	if _, err := connector(f, next["access_token"].(string), "managed", "agent"); err != nil {
		t.Fatal("recovered access token does not retain its authorized worker binding")
	}
}

func TestRepeatedResponseTypeReturnsErrorToRegisteredCallback(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none"}`)
	query, err := url.ParseQuery(authorizeQuery(client["client_id"].(string), nil))
	if err != nil {
		t.Fatal(err)
	}
	query.Add("response_type", "code")
	result := redirectParams(t, f.decide(query.Encode(), "deny", `[]`, true))
	if result.Get("error") != "invalid_request" || result.Get("state") != "xyz" || result.Get("iss") != origin || result.Has("code") {
		t.Fatal("registered callback did not receive the correlated protocol error")
	}
}

func TestAuthorizationFailuresStayOnThePageOrReturnToTheClient(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"client_secret_post"}`)
	id, secret := client["client_id"].(string), client["client_secret"].(string)

	// An unregistered redirect is never followed.
	if w := f.decide(authorizeQuery(id, map[string]string{"redirect_uri": "https://evil.test/cb"}), "deny", `[]`, true); w.Code != 400 {
		t.Fatalf("foreign redirect: %d %s", w.Code, w.Body.String())
	}
	// A missing or plain PKCE challenge returns an error to the client.
	if p := redirectParams(t, f.decide(authorizeQuery(id, map[string]string{"code_challenge_method": "plain"}), "approve", `[]`, true)); p.Get("error") != "invalid_request" {
		t.Fatalf("plain PKCE: %v", p)
	}
	if p := redirectParams(t, f.decide(authorizeQuery(id, map[string]string{"resource": "https://other.test/mcp"}), "approve", `[]`, true)); p.Get("error") != "invalid_target" {
		t.Fatalf("foreign resource: %v", p)
	}
	if p := redirectParams(t, f.decide(authorizeQuery(id, nil), "deny", `[]`, true)); p.Get("error") != "access_denied" || p.Get("state") != "xyz" {
		t.Fatalf("denial: %v", p)
	}

	code := redirectParams(t, f.decide(authorizeQuery(id, nil), "approve", `[{"project_id":"managed","worker_id":"agent","access":"read"}]`, true)).Get("code")
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {id}, "redirect_uri": {"https://client.test/cb"}, "code_verifier": {verifier}}
	if w := f.token(form); w.Code != http.StatusUnauthorized {
		t.Fatalf("missing client secret: %d", w.Code)
	}
	// Client authentication precedes the code, so the code survives that failure.
	form.Set("client_secret", secret)
	if w := f.token(form); w.Code != 200 {
		t.Fatalf("authenticated exchange: %d %s", w.Code, w.Body.String())
	}
	code = redirectParams(t, f.decide(authorizeQuery(id, nil), "approve", `[{"project_id":"managed","worker_id":"agent","access":"read"}]`, true)).Get("code")
	form.Set("code", code)
	form.Set("code_verifier", strings.Repeat("x", 43))
	if w := f.token(form); w.Code != 400 {
		t.Fatalf("wrong verifier: %d", w.Code)
	}
}

func TestOAuthWorkerOptionsRetainAndEditWorkerBeyondFirstPage(t *testing.T) {
	f := newFixture(t)
	tx, err := f.store.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	last := "retained-" + strings.Repeat("w", 130)
	for i := range 200 {
		id := fmt.Sprintf("worker-%03d", i)
		if i == 199 {
			id = last
		}
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO workers VALUES('managed',?,?)`, id, fmt.Sprintf("Worker %03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Roster fixture"}`)["client_id"].(string)
	auth := authorizeQuery(client, nil)
	get := func(path string) map[string]any {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, origin+path, nil)
		request.AddCookie(f.cookie)
		w := f.do(request)
		if w.Code != http.StatusOK {
			t.Fatalf("roster read: %d", w.Code)
		}
		return decode(t, w)
	}
	view := get("/api/v1/oauth/authorization?" + auth)
	described := view["projects"].([]any)[0].(map[string]any)
	if len(described["workers"].([]any)) != 200 {
		t.Fatal("consent prefix is not bounded")
	}
	otherAuth := authorizeQuery(client, map[string]string{"state": "independent-consent"})
	otherView := get("/api/v1/oauth/authorization?" + otherAuth)
	originalWitness := view["consent_context"].(string)
	otherWitness := otherView["consent_context"].(string)
	if len(originalWitness) != 43 || len(otherWitness) != 43 || originalWitness == otherWitness {
		t.Fatal("independently reviewed requests did not receive distinct bounded witnesses")
	}
	other := redirectParams(t, f.decideWithConsent(otherAuth, "deny", `[]`, otherWitness, true))
	if other.Get("error") != "access_denied" || other.Get("state") != "independent-consent" || other.Has("code") {
		t.Fatal("authorized denial did not preserve its own request state")
	}
	cursor := described["worker_cursor"].(string)
	values := url.Values{"request": {auth}, "cursor": {cursor}, "consent_context": {originalWitness}}
	tail := get("/api/v1/oauth/authorization/projects/managed/workers?" + values.Encode())
	if workers := tail["workers"].([]any); len(workers) != 1 || workers[0].(map[string]any)["id"] != last || tail["cursor"] != nil {
		t.Fatal("consent continuation did not return exact worker 201")
	}
	code := redirectParams(t, f.decide(auth, "approve", fmt.Sprintf(`[{"project_id":"managed","worker_id":%q,"access":"write"}]`, last), true)).Get("code")
	w := f.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "code_verifier": {verifier}})
	if w.Code != http.StatusOK {
		t.Fatalf("approval of exact worker 201: %d", w.Code)
	}
	app := get("/api/v1/oauth/apps")["apps"].([]any)[0].(map[string]any)
	appProject := app["projects"].([]any)[0].(map[string]any)
	if workers := appProject["worker_ids"].([]any); len(workers) != 1 || workers[0] != last || appProject["can_edit_workers"] != true || appProject["available_workers"] != nil {
		t.Fatal("app did not preserve bound worker outside options page")
	}
	endpoint := "/api/v1/oauth/apps/" + app["id"].(string) + "/projects/managed/workers"
	prefix := get(endpoint)
	if len(prefix["workers"].([]any)) != 200 {
		t.Fatal("edit options prefix is not bounded")
	}
	options := get(endpoint + "?cursor=" + url.QueryEscape(prefix["cursor"].(string)))
	if workers := options["workers"].([]any); len(workers) != 1 || workers[0].(map[string]any)["id"] != last {
		t.Fatal("edit continuation did not return worker 201")
	}
	edit := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, origin+endpoint, strings.NewReader(body))
		request.AddCookie(f.cookie)
		request.Header.Set("Origin", origin)
		request.Header.Set("Content-Type", "application/json")
		return f.do(request)
	}
	if w := edit(fmt.Sprintf(`{"all":false,"expected_worker_ids":[%q],"worker_ids":["agent",%q]}`, last, last)); w.Code != http.StatusOK {
		t.Fatalf("save with off-page worker: %d", w.Code)
	}
	// A second editor still holding its genuine earlier selection must
	// refresh instead of silently overwriting the first editor's change.
	if w := edit(fmt.Sprintf(`{"all":true,"expected_worker_ids":[%q],"worker_ids":[]}`, last)); w.Code != http.StatusConflict ||
		decode(t, w)["error"].(map[string]any)["code"] != "connector_workers_changed" {
		t.Fatalf("stale second editor: %d", w.Code)
	}
	after := get("/api/v1/oauth/apps")["apps"].([]any)[0].(map[string]any)["projects"].([]any)[0].(map[string]any)["worker_ids"].([]any)
	if len(after) != 2 || after[0] != "agent" || after[1] != last {
		t.Fatal("edit did not preserve the active off-page selection")
	}
	if w := edit(fmt.Sprintf(`{"all":true,"expected_worker_ids":[%q,"agent"],"worker_ids":[]}`, last)); w.Code != http.StatusOK {
		t.Fatalf("switch retained worker set to all: %d", w.Code)
	}
}

func TestConnectedAppsPagesCompleteGrants(t *testing.T) {
	f := newFixture(t)
	if _, err := f.store.DB().ExecContext(t.Context(),
		`UPDATE grants SET can_write=1,can_manage=1 WHERE credential_id='human' AND project_id='readable'`); err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest(http.MethodPost, origin+"/api/v1/projects/managed/browser-session", nil)
	login.SetPathValue("project_id", "managed")
	login.Header.Set("Authorization", "Bearer "+humanToken)
	login.Header.Set("X-FC-Instance", f.store.InstanceID())
	_, cookie, err := f.store.CreateBrowserSessionWithOptions(login, strings.Repeat("b", 32), true, true)
	if err != nil {
		t.Fatal(err)
	}
	f.cookie = cookie
	expected := map[string]map[string]bool{
		"First fixture":  {"managed": true, "readable": true},
		"Second fixture": {"managed": true},
	}
	for _, name := range []string{"First fixture", "Second fixture"} {
		client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"` + name + `"}`)["client_id"].(string)
		selections := `[{"project_id":"managed","worker_id":"agent","access":"write"}]`
		if name == "First fixture" {
			selections = `[{"project_id":"managed","worker_id":"agent","access":"write"},{"project_id":"readable","worker_id":"agent","access":"write"}]`
		}
		code := redirectParams(t, f.decide(authorizeQuery(client, nil), "approve", selections, true)).Get("code")
		w := f.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "code_verifier": {verifier}})
		if w.Code != http.StatusOK {
			t.Fatalf("consent exchange failed: %d", w.Code)
		}
	}
	read := func(cursor string) map[string]any {
		r := httptest.NewRequest(http.MethodGet, origin+"/api/v1/oauth/apps?limit=1&cursor="+url.QueryEscape(cursor), nil)
		r.AddCookie(f.cookie)
		w := f.do(r)
		if w.Code != http.StatusOK {
			t.Fatalf("connected-app page failed: %d", w.Code)
		}
		return decode(t, w)
	}
	one := read("")
	cursor, ok := one["cursor"].(string)
	if !ok || cursor == "" {
		t.Fatal("missing continuation")
	}
	two := read(cursor)
	ids := map[string]bool{}
	for _, page := range []map[string]any{one, two} {
		apps := page["apps"].([]any)
		if len(apps) != 1 {
			t.Fatalf("page contained %d entries", len(apps))
		}
		app := apps[0].(map[string]any)
		projects := app["projects"].([]any)
		observed := map[string]bool{}
		for _, project := range projects {
			observed[project.(map[string]any)["project_id"].(string)] = true
		}
		want := expected[app["client_name"].(string)]
		if len(projects) != len(want) || !maps.Equal(observed, want) || app["can_disconnect"] != true {
			t.Fatal("page did not retain the complete managed grant")
		}
		ids[app["id"].(string)] = true
	}
	if len(ids) != 2 || two["cursor"] != nil {
		t.Fatal("continuation did not enumerate exactly two grants")
	}
}

func TestConnectedAppsListAndDisconnect(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Synthetic"}`)["client_id"].(string)
	code := redirectParams(t, f.decide(authorizeQuery(client, nil), "approve", `[{"project_id":"managed","worker_id":"agent","access":"write"}]`, true)).Get("code")
	tokens := decode(t, f.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "code_verifier": {verifier}}))
	access := tokens["access_token"].(string)

	list := httptest.NewRequest(http.MethodGet, origin+"/api/v1/oauth/apps", nil)
	if w := f.do(list); w.Code != http.StatusUnauthorized {
		t.Fatalf("apps without sign-in: %d", w.Code)
	}
	list.AddCookie(f.cookie)
	apps := decode(t, f.do(list))["apps"].([]any)
	app := apps[0].(map[string]any)
	if len(apps) != 1 || app["client_name"] != "Synthetic" || app["redirect_host"] != "client.test" || app["can_disconnect"] != true || app["projects"].([]any)[0].(map[string]any)["access"] != "write" {
		t.Fatalf("apps %v", apps)
	}
	remove := func(origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodDelete, "https://fc.test/api/v1/oauth/apps/"+app["id"].(string), nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.AddCookie(f.cookie)
		return f.do(r)
	}
	if w := remove(""); w.Code != http.StatusForbidden {
		t.Fatalf("disconnect without origin: %d", w.Code)
	}
	if w := remove(origin); w.Code != 200 {
		t.Fatalf("disconnect: %d %s", w.Code, w.Body.String())
	}
	if _, err := connector(f, access, "managed", "agent"); err == nil {
		t.Fatal("access survived disconnect")
	}
	if w := f.do(list); len(decode(t, w)["apps"].([]any)) != 0 {
		t.Fatal("disconnected app still listed")
	}
}

// A project the sign-in came to manage after signing in counts at once on the
// Connected apps page, so its grants can be disconnected without signing in again.
func TestConnectedAppsUseCurrentManagementNotTheFrozenSignIn(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Synthetic"}`)["client_id"].(string)
	code := redirectParams(t, f.decide(authorizeQuery(client, nil), "approve", `[{"project_id":"managed","worker_id":"agent","access":"write"}]`, true)).Get("code")
	f.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "code_verifier": {verifier}})
	var credential string
	if err := f.store.DB().QueryRow(`SELECT credential_id FROM oauth_grants`).Scan(&credential); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES('` + credential + `','readable',1,1,0)`,
		`INSERT INTO connector_credentials(credential_id,project_id,worker_id) VALUES('` + credential + `','readable','*')`,
	} {
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	list := func() map[string]any {
		r := httptest.NewRequest(http.MethodGet, origin+"/api/v1/oauth/apps", nil)
		r.AddCookie(f.cookie)
		return decode(t, f.do(r))["apps"].([]any)[0].(map[string]any)
	}
	if app := list(); app["can_disconnect"] != false {
		t.Fatalf("grant covering an unmanaged project: %v", app)
	}
	if _, err := f.store.DB().Exec(`UPDATE grants SET can_write=1,can_manage=1 WHERE credential_id='human' AND project_id='readable'`); err != nil {
		t.Fatal(err)
	}
	app := list()
	if app["can_disconnect"] != true {
		t.Fatalf("management gained after sign-in not honoured: %v", app)
	}
	r := httptest.NewRequest(http.MethodDelete, "https://fc.test/api/v1/oauth/apps/"+app["id"].(string), nil)
	r.Header.Set("Origin", origin)
	r.AddCookie(f.cookie)
	if w := f.do(r); w.Code != 200 {
		t.Fatalf("disconnect: %d %s", w.Code, w.Body.String())
	}
}

func TestRedirectWithPreservesCallbackQuerySpelling(t *testing.T) {
	const original = "https://client.example/callback?z=two%20words&a=%2f&z=second"
	server := &Server{issuer: "https://controller.example"}
	if !validRedirect(original) {
		t.Fatal("ordinary registered query was rejected")
	}
	redirect := server.redirectWith(authorizationRequest{redirectURI: original, state: "selection"}, url.Values{"code": {"example"}})
	const want = original + "&code=example&iss=https%3A%2F%2Fcontroller.example&state=selection"
	if redirect != want {
		t.Fatalf("callback URL = %q, want %q", redirect, want)
	}
}

// A live access token remains visible and manager-revocable after its
// refresh token naturally ages out. The audit records the disconnecting actor.
func TestConnectedAppsKeepsLiveAccessVisibleAndRecordsManager(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Synthetic"}`)["client_id"].(string)
	code := redirectParams(t, f.decide(authorizeQuery(client, nil), "approve", `[{"project_id":"managed","worker_id":"agent","access":"write"}]`, true)).Get("code")
	tokens := decode(t, f.token(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "code_verifier": {verifier}}))
	if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE oauth_grants SET refresh_expires_at=?", core.ReceiptTimestamp(time.Now().Add(-time.Second))); err != nil {
		t.Fatal(err)
	}
	if _, err := connector(f, tokens["access_token"].(string), "managed", "agent"); err != nil {
		t.Fatal("issued access is not usable after the stored refresh expiry")
	}
	list := httptest.NewRequest(http.MethodGet, origin+"/api/v1/oauth/apps", nil)
	list.AddCookie(f.cookie)
	apps := decode(t, f.do(list))["apps"].([]any)
	if len(apps) != 1 {
		t.Fatalf("expected the grant to remain connected, got %d", len(apps))
	}
	id := apps[0].(map[string]any)["id"].(string)
	edit := httptest.NewRequest(http.MethodPut, origin+"/api/v1/oauth/apps/"+id+"/projects/managed/workers", strings.NewReader(`{"all":true,"expected_worker_ids":["agent"]}`))
	edit.Header.Set("Origin", origin)
	edit.AddCookie(f.cookie)
	if w := f.do(edit); w.Code != http.StatusOK {
		t.Fatalf("authorized worker edit: %d %s", w.Code, w.Body.String())
	}
	remove := httptest.NewRequest(http.MethodDelete, origin+"/api/v1/oauth/apps/"+id, nil)
	remove.Header.Set("Origin", origin)
	remove.AddCookie(f.cookie)
	if w := f.do(remove); w.Code != http.StatusOK {
		t.Fatalf("disconnect: %d %s", w.Code, w.Body.String())
	}
	var actor string
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT actor_id FROM events WHERE event_type='credentials.revoked' AND project_id='managed'").Scan(&actor); err != nil || actor != "human-principal" {
		t.Fatalf("disconnect audit did not identify the signed-in manager: %v", err)
	}
}

func TestAuthorizationAndTokenIgnoreRepeatedUnknownExtensions(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Synthetic extension client"}`)["client_id"].(string)
	q, err := url.ParseQuery(authorizeQuery(client, nil))
	if err != nil {
		t.Fatal(err)
	}
	q["extension_hint"] = []string{"one", "two"}
	code := redirectParams(t, f.decide(q.Encode(), "approve", `[{"project_id":"managed","worker_id":"agent","access":"write"}]`, true)).Get("code")
	w := f.token(url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client},
		"code_verifier": {verifier}, "extension_hint": {"one", "two"},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("ordinary exchange with ignored extensions: status=%d", w.Code)
	}
}

func TestOAuthClientAuthenticationFailureCarriesChallenge(t *testing.T) {
	out := httptest.NewRecorder()
	clientAuthenticationFailure(out)
	if out.Code != http.StatusUnauthorized || out.Header().Get("WWW-Authenticate") != `Basic realm="FireController"` {
		t.Fatal("invalid_client response did not include the applicable Basic challenge")
	}
}
