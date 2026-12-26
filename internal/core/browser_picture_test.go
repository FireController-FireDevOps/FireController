package core

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func pictureRequest(s *Store, method, project string, cookie *http.Cookie) *http.Request {
	r := httptest.NewRequest(method, "http://localhost/", nil)
	r.SetPathValue("project_id", project)
	r.Header.Set("Origin", "http://localhost")
	r.Header.Set("X-FC-Instance", s.InstanceID())
	r.AddCookie(cookie)
	return r
}

func pictureRead(s *Store, method, project string, cookie *http.Cookie) *http.Request {
	r := pictureRequest(s, method, project, cookie)
	r.Header.Set("X-FC-Browser-Session", strings.TrimPrefix(cookie.Name, "fc-local-browser-"))
	return r
}

func connectorPicture(t *testing.T, s *Store, project, worker string) *http.Cookie {
	t.Helper()
	scope, err := s.Scope(multiConnectorRequest(s, project, worker), "read")
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.CreatePictureSession(t.Context(), scope, strings.Repeat("a", 32), false)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: session.CookieName, Value: session.CookieValue}
}

// A connector may see its own project as its own worker, and nothing else, by
// every route a page can take: opening, adopting, switching and renewing.
func TestConnectorPictureSessionStaysInItsProjectAndWorker(t *testing.T) {
	s, _ := multiConnectorFixture(t, 3)
	multiConnectorBind(t, s, 0, 1)
	cookie := connectorPicture(t, s, "project-00", "worker")
	denied := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	if scope, err := s.Scope(pictureRead(s, "GET", "project-00", cookie), "read"); err != nil || scope.WorkerID != "worker" || !scope.readOnly {
		t.Fatalf("own project: %+v %v", scope, err)
	}
	// project-01 is bound to the same connector, project-02 is not; a session
	// covers neither.
	for _, other := range []string{"project-01", "project-02"} {
		_, err := s.Scope(pictureRead(s, "GET", other, cookie), "read")
		denied("reading "+other, err)
		_, _, err = s.AdoptBrowserSession(pictureRequest(s, "POST", other, cookie), other, strings.Repeat("b", 32))
		denied("adopting "+other, err)
		_, _, err = s.SwitchBrowserSession(pictureRead(s, "POST", "project-00", cookie), other, strings.Repeat("c", 32))
		denied("switching to "+other, err)
	}
	another := pictureRead(s, "GET", "project-00", cookie)
	another.Header.Set("X-FC-Worker", "other-worker")
	_, err := s.Scope(another, "read")
	denied("acting as an unbound worker", err)

	adopted, tab, err := s.AdoptBrowserSession(pictureRequest(s, "POST", "project-00", cookie), "project-00", strings.Repeat("d", 32))
	if err != nil || adopted.AllowWrites || adopted.CanEditPresentation || adopted.Projects != nil {
		t.Fatalf("adopting its own project: %+v %v", adopted, err)
	}
	before := multiConnectorExpiry(t, s, tab)
	renewed, tab, err := s.RenewBrowserSession(pictureRead(s, "POST", "project-00", tab))
	if err != nil || renewed.AllowWrites || multiConnectorExpiry(t, s, tab) != before || time.Until(time.Unix(before, 0)) > PictureSessionLifetime {
		t.Fatalf("renewal extended a picture session: %+v %v", renewed, err)
	}
	for _, c := range []*http.Cookie{cookie, tab} {
		_, err = s.Scope(pictureRead(s, "POST", "project-00", c), "write")
		denied("writing", err)
		_, err = s.AdminScope(pictureRead(s, "GET", "project-00", c))
		denied("managing", err)
		scope, err := s.Scope(pictureRead(s, "GET", "project-00", c), "read")
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Mutate(t.Context(), scope, Mutation{Operation: "test", Target: "test", Key: "blocked", Request: struct{}{}}, func(context.Context, *sql.Tx) (any, error) { return nil, nil })
		denied("mutating", err)
		_, err = s.CreatePictureSession(t.Context(), scope, strings.Repeat("e", 32), false)
		denied("a picture session from a picture session", err)
		_, _, err = s.OAuthConsentProjects(pictureRequest(s, "GET", "", c))
		denied("connected apps", err)
	}

	// An ordinary browser session is still refused to a connector.
	bearer := multiConnectorRequest(s, "project-00", "worker")
	bearer.Host = "localhost"
	_, _, err = s.CreateBrowserSession(bearer, strings.Repeat("f", 32))
	denied("an ordinary session for a connector", err)

	// The session ends with the access it was made from.
	multiConnectorExec(t, s, `UPDATE grants SET can_read=0,can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`)
	_, err = s.Scope(pictureRead(s, "GET", "project-00", tab), "read")
	denied("reading after the grant ended", err)
	other := connectorPicture(t, s, "project-01", "worker")
	multiConnectorExec(t, s, `UPDATE credentials SET revoked=1 WHERE id='connector'`)
	_, err = s.Scope(pictureRead(s, "GET", "project-01", other), "read")
	browserCoreCode(t, err, "unauthorized")
}

func multiConnectorExpiry(t *testing.T, s *Store, cookie *http.Cookie) int64 {
	t.Helper()
	var claims browserSessionClaims
	if err := s.browserSessionCodec().Decode(cookie.Name, cookie.Value, &claims); err != nil || !claims.Picture {
		t.Fatal("not a picture session", err)
	}
	return claims.ExpiresAt
}

// A caller cannot get a picture session for a project it cannot read, and no
// widened or lengthened claims are accepted.
func TestPictureSessionRefusesUnreadableProjectsAndWiderClaims(t *testing.T) {
	s, _, _ := streamFixture(t)
	r := browserCoreRequest(s, strings.Repeat("a", 32), &http.Cookie{Name: "unused", Value: "x"})
	r.Header = http.Header{"Authorization": {"Bearer synthetic-core-stream-token-1234567"}}
	scope, err := s.Scope(r, "read")
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	forged := scope
	forged.ProjectID = "another-project"
	if _, err := s.CreatePictureSession(t.Context(), forged, id, false); err == nil {
		t.Fatal("made a session for an unreadable project")
	}
	good := browserSessionClaims{SessionID: id, InstanceID: s.instanceID, ProjectID: "project", CredentialHash: scope.tokenHash, ExpiresAt: time.Now().Add(time.Minute).Unix(), Picture: true}
	for name, change := range map[string]func(*browserSessionClaims){
		"":                 func(*browserSessionClaims) {},
		"writes":           func(c *browserSessionClaims) { c.AllowWrites = true },
		"presentation":     func(c *browserSessionClaims) { c.CanEditPresentation = true },
		"several projects": func(c *browserSessionClaims) { c.ProjectGrants = "project:1" },
		"long life":        func(c *browserSessionClaims) { c.ExpiresAt = time.Now().Add(time.Hour).Unix() },
		"expired":          func(c *browserSessionClaims) { c.ExpiresAt = time.Now().Add(-time.Second).Unix() },
		"worker without picture": func(c *browserSessionClaims) {
			c.Picture, c.WorkerID, c.ExpiresAt = false, "worker", time.Now().Add(time.Hour).Unix()
		},
	} {
		claims := good
		change(&claims)
		cookie := &http.Cookie{Name: "fc-local-browser-" + id}
		cookie.Value, _ = s.browserSessionCodec().Encode(cookie.Name, claims)
		if _, err := s.Scope(pictureRead(s, "GET", "project", cookie), "read"); (err == nil) != (name == "") {
			t.Errorf("%q claims: %v", name, err)
		}
	}
}
