package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBrowserSignInOrderUsesInitialSignedSubsecond(t *testing.T) {
	older := browserCookieCandidate{id: "a", claims: browserSessionClaims{Deadline: 200, ExpiresAt: 100, SignInSubsecond: 15}}
	newer := browserCookieCandidate{id: "b", claims: browserSessionClaims{Deadline: 200, ExpiresAt: 100, SignInSubsecond: 25}}
	if compareBrowserCookieCandidates(newer, older) >= 0 || browserLoginOrderAmbiguous(newer.claims, older.claims) {
		t.Fatal("the newer verified sign-in must sort first, independent of session ID")
	}
	older.claims.ExpiresAt += 20 // Renewing the older session cannot make it the latest sign-in.
	if compareBrowserCookieCandidates(newer, older) >= 0 {
		t.Fatal("renewal changed sign-in order")
	}
	older.claims.Deadline--
	older.claims.SignInSubsecond = 35
	if compareBrowserCookieCandidates(newer, older) >= 0 {
		t.Fatal("order must use the original deadline before the subsecond")
	}
}

func TestBrowserSignInRanksFreshestCookieBeforeProbeLimit(t *testing.T) {
	s := &Store{instanceID: "fixture_instance", signingKey: make([]byte, 32)}
	codec := s.browserSessionCodec()
	r := httptest.NewRequest(http.MethodGet, "https://fixture.invalid/oauth/apps", nil)
	const count = browserSessionCookieLimit*2 + 1
	now := time.Now().Unix()
	for i := 1; i <= count; i++ {
		id := fmt.Sprintf("%032x", i)
		name := "__Host-fc-browser-" + id
		value, err := codec.Encode(name, browserSessionClaims{
			Family: id, Deadline: now + 600, SessionID: id, InstanceID: s.instanceID, ProjectID: "fixture_project",
			CredentialHash: strings.Repeat("1", 64), ExpiresAt: now + 300, SignInSubsecond: int32(i),
		})
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	if len(r.Header.Get("Cookie")) > 16<<10 {
		t.Fatal("browser fixture exceeds the server header limit")
	}
	candidates, err := s.browserCookieCandidates(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != count || candidates[0].id != fmt.Sprintf("%032x", count) {
		t.Fatal("candidate selection lost the latest signed cookie")
	}
}
