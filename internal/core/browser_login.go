package core

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// A browser sign-in is shared by every tab of one browser: cookies are already
// browser-wide, and only the X-FC-Browser-Session selector is per tab. A tab
// without its own selector can therefore adopt the freshest verified session
// cookie this request carries. Adoption copies that session's frozen grants
// and expiry into a new tab selector; it never extends or widens access.

// BrowserLoginHeader names the login behind a browser session, on answers and on
// a tab's requests to open another one. A browser can hold two logins, and a tab
// that names its own is never given the other's session.
const BrowserLoginHeader = "X-FC-Browser-Login"

// browserLoginAny asks for whichever login the browser used last.
const browserLoginAny = "any"

// browserLoginID tells logins apart without revealing anything about them.
func (s *Store) browserLoginID(credentialHash string) string {
	mac := hmac.New(sha256.New, s.signingKey)
	_, _ = mac.Write([]byte("firecontroller/browser-login/v1/" + credentialHash))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

type browserCookieCandidate struct {
	id     string
	claims browserSessionClaims
}

// browserCookieCandidates decodes this instance's unexpired session cookies,
// freshest first. Cookies of other instances on the same host are ignored.
// The HTTP header limit bounds decoding; authority probes are bounded
// separately, after ranking, so header order cannot drop the freshest one.
func (s *Store) browserCookieCandidates(r *http.Request) []browserCookieCandidate {
	prefix := "__Host-fc-browser-"
	if BrowserSessionLocalHTTP(r) {
		prefix = "fc-local-browser-"
	}
	codec := s.browserSessionCodec()
	now := time.Now()
	seen := map[string]bool{}
	var out []browserCookieCandidate
	for _, cookie := range r.Cookies() {
		if seen[cookie.Name] || !strings.HasPrefix(cookie.Name, prefix) || len(cookie.Value) > 4096 {
			continue
		}
		seen[cookie.Name] = true
		id := strings.TrimPrefix(cookie.Name, prefix)
		var claims browserSessionClaims
		if !browserSessionID.MatchString(id) || !s.decodeBrowserCookie(codec, cookie.Name, cookie.Value, &claims) || claims.SessionID != id || claims.InstanceID != s.instanceID || !browserClaimsShape(claims, now) {
			continue
		}
		out = append(out, browserCookieCandidate{id, claims})
	}
	slices.SortFunc(out, func(a, b browserCookieCandidate) int {
		if a.claims.ExpiresAt != b.claims.ExpiresAt {
			if a.claims.ExpiresAt > b.claims.ExpiresAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.id, b.id)
	})
	return out
}

// BrowserLogin is the verified browser-wide sign-in carried by this request's
// cookies: the freshest session whose credential and project are still current.
type BrowserLogin struct {
	scope  Scope
	claims browserSessionClaims
}

// PrincipalID identifies the signed-in credential's principal.
func (l BrowserLogin) PrincipalID() string { return l.scope.PrincipalID }

func (s *Store) browserLogin(r *http.Request) (BrowserLogin, error) {
	candidates := s.browserCookieCandidates(r)
	if wanted := r.Header.Get(BrowserLoginHeader); wanted != "" && wanted != browserLoginAny {
		candidates = slices.DeleteFunc(candidates, func(candidate browserCookieCandidate) bool {
			return s.browserLoginID(candidate.claims.CredentialHash) != wanted
		})
	}
	if len(candidates) > browserSessionCookieLimit*2 {
		candidates = candidates[:browserSessionCookieLimit*2]
	}
	for _, candidate := range candidates {
		probe := r.Clone(r.Context())
		probe.Method = http.MethodGet
		probe.Header = http.Header{"Cookie": r.Header.Values("Cookie")}
		probe.Header.Set("X-FC-Browser-Session", candidate.id)
		probe.Header.Set("X-FC-Instance", s.instanceID)
		probe.SetPathValue("project_id", candidate.claims.ProjectID)
		scope, claims, err := s.browserScope(probe)
		if err == nil {
			return BrowserLogin{scope, claims}, nil
		}
		var failure *Error
		if !errors.As(err, &failure) || failure.Status >= 500 {
			return BrowserLogin{}, err
		}
	}
	return BrowserLogin{}, Fail("unauthorized", "Sign in to FireController in this browser first.", 401)
}

// openBrowserSession finds the session this browser already has for the same
// login, project and access, so that opening the project again shares it rather
// than adding a cookie. Only a page that sends BrowserLoginHeader expects that.
func (s *Store) openBrowserSession(r *http.Request, source browserSessionClaims, target browserProjectGrant) (*http.Cookie, int64, error) {
	if r.Header.Get(BrowserLoginHeader) == "" {
		return nil, 0, nil
	}
	for _, candidate := range s.browserCookieCandidates(r) {
		claims := candidate.claims
		if claims.CredentialHash != source.CredentialHash || claims.ProjectID != target.id || claims.Picture != source.Picture ||
			claims.AllowWrites != target.writes || claims.CanEditPresentation != target.presentation || !browserProjectGrantsValid(claims) {
			continue
		}
		if claims.Family != source.Family {
			revoked, err := s.browserFamilyRevoked(r, claims.Family)
			if err != nil {
				return nil, 0, err
			}
			if revoked {
				continue
			}
		}
		cookie := browserSessionCookie(r, candidate.id)
		if sent, err := r.Cookie(cookie.Name); err == nil {
			cookie.Value = sent.Value
			return cookie, claims.ExpiresAt, nil
		}
	}
	return nil, 0, nil
}

// CurrentBrowserLogin verifies the browser-wide sign-in without a tab selector.
// It refuses bearer and selector authentication so neither can be confused
// with cookie authority.
func (s *Store) CurrentBrowserLogin(r *http.Request) (BrowserLogin, error) {
	if len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("X-FC-Browser-Session")) != 0 {
		return BrowserLogin{}, Fail("unauthorized", "Use only the browser sign-in for this request.", 401)
	}
	return s.browserLogin(r)
}

// grants lists the login's current project grants (see browserCurrentGrants),
// or its one project for a session created without project switching.
func (s *Store) loginGrants(ctx context.Context, tx *sql.Tx, l BrowserLogin) ([]browserProjectGrant, error) {
	if l.claims.ProjectGrants == "" {
		return []browserProjectGrant{{id: l.claims.ProjectID, writes: l.claims.AllowWrites, presentation: l.claims.CanEditPresentation}}, nil
	}
	return s.browserCurrentGrants(ctx, tx, l.scope, l.claims)
}

// AdoptBrowserSession gives a tab without a selector a session from the
// browser-wide sign-in: the project's open one, or else its own. An empty project reference selects the login's project.
func (s *Store) AdoptBrowserSession(r *http.Request, projectReference, id string) (BrowserSession, *http.Cookie, error) {
	if err := BrowserSessionOrigin(r, true); err != nil {
		return BrowserSession{}, nil, err
	}
	if !browserSessionID.MatchString(id) {
		return BrowserSession{}, nil, Fail("validation_failed", "Provide a new 32-character lowercase hexadecimal session identity.", 400)
	}
	login, err := s.CurrentBrowserLogin(r)
	if err != nil {
		return BrowserSession{}, nil, err
	}
	project := login.claims.ProjectID
	if projectReference != "" {
		if project, err = s.ResolveProjectID(r.Context(), projectReference); err != nil {
			var failure *Error
			if errors.As(err, &failure) && failure.Status < 500 {
				return BrowserSession{}, nil, Fail("forbidden", "The browser sign-in does not include this project.", 403)
			}
			return BrowserSession{}, nil, err
		}
	}
	var target *browserProjectGrant
	err = s.Read(r.Context(), login.scope, func(ctx context.Context, tx *sql.Tx) error {
		grants, err := s.loginGrants(ctx, tx, login)
		for i := range grants {
			if grants[i].id == project {
				target = &grants[i]
				break
			}
		}
		return err
	})
	if err != nil {
		return BrowserSession{}, nil, err
	}
	if target == nil {
		return BrowserSession{}, nil, Fail("forbidden", "The browser sign-in does not include this project.", 403)
	}
	return s.mintBrowserProjectSession(r, login.scope, login.claims, *target, id)
}

// ExpireBrowserSessions signs this browser out everywhere: it expires every
// decodable session cookie of this instance, including expired ones.
func (s *Store) ExpireBrowserSessions(r *http.Request) ([]*http.Cookie, error) {
	families := map[string]int64{}
	prefix := "__Host-fc-browser-"
	if BrowserSessionLocalHTTP(r) {
		prefix = "fc-local-browser-"
	}
	codec := s.browserSessionCodec().MaxAge(0)
	seen := map[string]bool{}
	var out []*http.Cookie
	for _, cookie := range r.Cookies() {
		if !strings.HasPrefix(cookie.Name, prefix) || len(cookie.Value) > 4096 {
			continue
		}

		id := strings.TrimPrefix(cookie.Name, prefix)
		var claims browserSessionClaims
		// Signature validity, not expiry, proves ownership by this instance.
		if !browserSessionID.MatchString(id) || !s.decodeBrowserCookie(codec, cookie.Name, cookie.Value, &claims) || claims.SessionID != id || claims.InstanceID != s.instanceID {
			continue
		}
		if claims.Family != "" && claims.Deadline > time.Now().Unix() {
			families[claims.Family] = claims.Deadline
		}
		if seen[cookie.Name] {
			continue
		}
		seen[cookie.Name] = true
		expired := browserSessionCookie(r, id)
		expired.MaxAge, expired.Expires = -1, time.Unix(1, 0).UTC()
		out = append(out, expired)
	}
	return out, s.revokeBrowserFamilies(r.Context(), families)
}
