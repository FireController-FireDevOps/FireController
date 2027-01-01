package core

import (
	"crypto/hmac"
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/gorilla/securecookie"
)

func oldBrowserCodec(s *Store) *securecookie.SecureCookie {
	key := func(purpose string) []byte {
		mac := hmac.New(sha256.New, s.signingKey)
		mac.Write([]byte("firecontroller/browser-session/" + purpose + "/v1"))
		return mac.Sum(nil)
	}
	codec := securecookie.New(key("signing"), key("encryption"))
	codec.SetSerializer(securecookie.JSONEncoder{})
	return codec.MaxAge(86400).MaxLength(4096)
}
func TestNewDatabaseRefusesOldBrowserCookies(t *testing.T) {
	s, _, _ := streamFixture(t)
	if err := s.EnsureOAuthSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, c := browserCoreSession(t, s)
	if _, err := s.CurrentBrowserSession(browserCoreRequest(s, id, c)); err != nil {
		t.Fatal(err)
	}
	var claims browserSessionClaims
	if err := s.browserSessionCodec().Decode(c.Name, c.Value, &claims); err != nil {
		t.Fatal(err)
	}
	old := *c
	var err error
	if old.Value, err = oldBrowserCodec(s).Encode(c.Name, claims); err != nil {
		t.Fatal(err)
	}
	_, err = s.CurrentBrowserSession(browserCoreRequest(s, id, &old))
	browserCoreCode(t, err, "unauthorized")
}
func TestBrowserSignOutRevokesOtherProjectWithoutItsCookie(t *testing.T) {
	s := browserSwitchFixture(t)
	id, next := strings.Repeat("a", 32), strings.Repeat("b", 32)
	_, source := browserSwitchLogin(t, s, "project", id, true)
	_, dest, _, err := s.SwitchBrowserSession(browserSwitchRequest(s, "project", id, source), "read", next)
	if err != nil {
		t.Fatal(err)
	}
	// Only the destination is still in the cookie jar.
	if _, err = s.ExpireBrowserSessions(browserCoreRequest(s, next, dest)); err != nil {
		t.Fatal(err)
	}
	_, err = s.CurrentBrowserSession(browserCoreRequest(s, id, source))
	browserCoreCode(t, err, "unauthorized")
	// A stale destination can't be handed to a newly signed-in tab.
	_, fresh := browserSwitchLogin(t, s, "project", id, true)
	r := browserSwitchRequest(s, "project", id, fresh)
	r.AddCookie(dest)
	offered := strings.Repeat("c", 32)
	got, _, _, err := s.SwitchBrowserSession(r, "read", offered)
	if err != nil || got.SessionID != offered {
		t.Fatal("reused a revoked session", err)
	}
}
