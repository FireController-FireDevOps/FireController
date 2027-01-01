package core

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// OAuth uses the freshest verified session cookie as browser-wide sign-in.
type browserCookieCandidate struct {
	id     string
	claims browserSessionClaims
}

// browserCookieCandidates decodes this instance's unexpired session cookies,
// freshest first. A verified name cannot have a duplicate on this request.
// Cookies of other instances on the same host are ignored. The HTTP header
// and envelope limits bound decoding; authority probes are bounded separately.
func (s *Store) browserCookieCandidates(r *http.Request) ([]browserCookieCandidate, error) {
	prefix := "__Host-fc-browser-"
	if BrowserSessionLocalHTTP(r) {
		prefix = "fc-local-browser-"
	}
	codec := s.browserSessionCodec()
	now := time.Now()
	cookies := r.Cookies()
	names := map[string]bool{}
	for _, cookie := range cookies {
		if id, ok := strings.CutPrefix(cookie.Name, prefix); ok && browserSessionID.MatchString(id) {
			_, duplicate := names[id]
			names[id] = duplicate
		}
	}
	var out []browserCookieCandidate
	for _, cookie := range cookies {
		id, prefixed := strings.CutPrefix(cookie.Name, prefix)
		duplicate, session := names[id]
		if !prefixed || !session || len(cookie.Value) > 4096 {
			continue
		}
		var claims browserSessionClaims
		if !s.decodeBrowserCookie(codec, cookie.Name, cookie.Value, &claims) || claims.SessionID != id || claims.InstanceID != s.instanceID || claims.Picture || !browserSessionExpiryValid(claims.ExpiresAt, now) || claims.SignInSubsecond < 0 || claims.SignInSubsecond > int32(time.Second) {
			continue
		}
		if duplicate {
			return nil, Fail("conflict", "This browser sent more than one cookie for a current sign-in. Reconnect to FireController before continuing.", http.StatusConflict)
		}
		out = append(out, browserCookieCandidate{id, claims})
	}
	slices.SortFunc(out, compareBrowserCookieCandidates)
	return out, nil
}

func compareBrowserCookieCandidates(a, b browserCookieCandidate) int {
	if order := cmp.Compare(b.claims.Deadline, a.claims.Deadline); order != 0 {
		return order
	}
	if order := cmp.Compare(b.claims.SignInSubsecond, a.claims.SignInSubsecond); order != 0 {
		return order
	}
	return strings.Compare(a.id, b.id)
}

// Renewal moves the idle expiry. Only the original deadline orders sign-ins.
func browserLoginOrderAmbiguous(a, b browserSessionClaims) bool {
	return a.Deadline == b.Deadline && (a.SignInSubsecond == 0 || b.SignInSubsecond == 0 || a.SignInSubsecond == b.SignInSubsecond)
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
	candidates, err := s.browserCookieCandidates(r)
	if err != nil {
		return BrowserLogin{}, err
	}
	var selected *BrowserLogin
	probes := 0
	for _, candidate := range candidates {
		if selected != nil {
			if candidate.claims.Deadline < selected.claims.Deadline {
				break
			}
			if !browserLoginOrderAmbiguous(selected.claims, candidate.claims) {
				continue
			}
		}
		if probes == browserSessionCookieLimit*2 {
			if selected == nil {
				break
			}
			if selected.claims.CredentialHash != candidate.claims.CredentialHash {
				// An unprobed tie must not decide which credential gets the
				// request. Keep the database bound and ask for a fresh sign-in.
				return BrowserLogin{}, Fail("conflict", "More than one current sign-in has the same order. Select one account by signing out of the others or signing in again.", http.StatusConflict)
			}
			continue
		}
		probes++
		probe := r.Clone(r.Context())
		probe.Method = http.MethodGet
		probe.Header = http.Header{"Cookie": r.Header.Values("Cookie")}
		probe.Header.Set("X-FC-Browser-Session", candidate.id)
		probe.Header.Set("X-FC-Instance", s.instanceID)
		probe.SetPathValue("project_id", candidate.claims.ProjectID)
		scope, claims, err := s.browserScope(probe)
		if err == nil {
			if selected == nil {
				selected = &BrowserLogin{scope, claims}
			} else if selected.scope.PrincipalID != scope.PrincipalID {
				return BrowserLogin{}, Fail("conflict", "More than one current sign-in has the same order. Select one account by signing out of the others or signing in again.", http.StatusConflict)
			}
			continue
		}
		var failure *Error
		if !errors.As(err, &failure) || failure.Status >= 500 {
			return BrowserLogin{}, err
		}
	}
	if selected != nil {
		return *selected, nil
	}
	return BrowserLogin{}, Fail("unauthorized", "Sign in to FireController in this browser first.", 401)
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

// ExpireBrowserSessions ends every signed-in family presented by this browser.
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
