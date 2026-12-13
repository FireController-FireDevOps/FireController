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
// freshest first. Cookies of other instances on the same host are ignored.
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
		if !browserSessionID.MatchString(id) || codec.Decode(cookie.Name, cookie.Value, &claims) != nil || claims.SessionID != id || claims.InstanceID != s.instanceID || !browserSessionExpiryValid(claims.ExpiresAt, now) || claims.SignInSubsecond < 0 || claims.SignInSubsecond > int32(time.Second) {
			continue
		}
		out = append(out, browserCookieCandidate{id, claims})
		if len(out) == browserSessionCookieLimit*2 {
			break
		}
	}
	slices.SortFunc(out, compareBrowserCookieCandidates)
	return out
}

func compareBrowserCookieCandidates(a, b browserCookieCandidate) int {
	if order := cmp.Compare(b.claims.ExpiresAt, a.claims.ExpiresAt); order != 0 {
		return order
	}
	if order := cmp.Compare(b.claims.SignInSubsecond, a.claims.SignInSubsecond); order != 0 {
		return order
	}
	return strings.Compare(a.id, b.id)
}

// Older cookies have no finer order within their signed expiry second.
func browserLoginOrderAmbiguous(a, b browserSessionClaims) bool {
	return a.ExpiresAt == b.ExpiresAt && (a.SignInSubsecond == 0 || b.SignInSubsecond == 0 || a.SignInSubsecond == b.SignInSubsecond)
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
	var selected *BrowserLogin
	for _, candidate := range s.browserCookieCandidates(r) {
		if selected != nil {
			if candidate.claims.ExpiresAt < selected.claims.ExpiresAt {
				break
			}
			if !browserLoginOrderAmbiguous(selected.claims, candidate.claims) {
				continue
			}
		}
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
