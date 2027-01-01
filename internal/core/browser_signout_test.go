package core

import (
	"crypto/hmac"
	"crypto/sha256"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/securecookie"
)

// Reproduce the installed codec independently. An old binary must reject
// cookies issued by the new one even when both have the same signing key.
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

func TestBrowserRenewalAcrossDeployAndRollback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := streamFixture(t)
		id, c := browserCoreSession(t, s)
		v1 := oldBrowserCodec(s)
		// Two tabs use the same selector. The old daemon renews just before
		// replacement. Its response might land after the new daemon's.
		oldCookie := func() *http.Cookie {
			copy := *c
			var err error
			copy.Value, err = v1.Encode(c.Name, map[string]any{
				"session_id": id, "project_id": "project", "instance_id": s.InstanceID(),
				"credential_hash": tokenHash("synthetic-core-stream-token-1234567"),
				"expires_at":      time.Now().Add(24 * time.Hour).Unix(),
				"allow_writes":    false, "can_edit_presentation": false,
			})
			if err != nil {
				t.Fatal(err)
			}
			return &copy
		}
		earlier := oldCookie()
		time.Sleep(time.Minute)
		late := oldCookie()
		// The steps docs/browser-session-renewal.md gives for going back.
		rollBack := func() {
			multiConnectorExec(t, s, "DROP TABLE browser_revocations; DELETE FROM metadata WHERE key='browser_cutover'; UPDATE metadata SET value='1' WHERE key='schema:oauth'")
		}
		// Simulate the old database, then start the new service twice.
		rollBack()
		restart := func() {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			var err error
			s, err = Open(t.Context(), s.dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.EnsureOAuthSchema(t.Context()); err != nil {
				t.Fatal(err)
			}
			if ok, err := MatchesBaselineSchema(t.Context(), s.DB()); err != nil || !ok {
				t.Fatal("upgraded schema differs from a new database's", ok, err)
			}
		}
		restart()
		defer func() { s.Close() }()
		_, renewed, err := s.RenewBrowserSession(renewalCoreRequest(s, id, earlier))
		if err != nil {
			t.Fatal(err)
		}
		if v1.Decode(c.Name, renewed.Value, &browserSessionClaims{}) == nil {
			t.Error("rollback accepted a new session")
		}
		time.Sleep(23 * time.Hour)
		restart()
		_, again, err := s.RenewBrowserSession(renewalCoreRequest(s, id, late))
		if err != nil {
			t.Fatal(err)
		}
		scope, err := s.Scope(browserCoreRequest(s, id, renewed), "read")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.ExpireBrowserSessions(browserCoreRequest(s, id, again)); err != nil {
			t.Fatal(err)
		}
		browserCoreCode(t, s.authorize(t.Context(), s.DB(), scope, "read"), "unauthorized")
		for _, copy := range []*http.Cookie{earlier, late, renewed, again} {
			_, err = s.CurrentBrowserSession(browserCoreRequest(s, id, copy))
			browserCoreCode(t, err, "unauthorized")
		}
		// Going back drops the record of that sign-out. Upgrading again must
		// not bring this release's sessions back to life.
		rollBack()
		time.Sleep(time.Second)
		restart()
		for _, copy := range []*http.Cookie{renewed, again} {
			_, err = s.CurrentBrowserSession(browserCoreRequest(s, id, copy))
			browserCoreCode(t, err, "unauthorized")
		}
	})
}

// Only an upgraded database has a cutover, so a new one takes no old cookie.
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

// Sessions now last longer than the day old cookies were promised.
func TestOldBrowserCookiesEndADayAfterTheUpgrade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := streamFixture(t)
		id, c := browserCoreSession(t, s)
		s.browserCutover = time.Now().Unix()
		old := *c
		var err error
		if old.Value, err = oldBrowserCodec(s).Encode(c.Name, map[string]any{
			"session_id": id, "project_id": "project", "instance_id": s.InstanceID(),
			"credential_hash": tokenHash("synthetic-core-stream-token-1234567"),
			"expires_at":      time.Now().Add(25 * time.Hour).Unix(),
		}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(24*time.Hour - time.Second)
		if _, err = s.CurrentBrowserSession(browserCoreRequest(s, id, &old)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		_, err = s.CurrentBrowserSession(browserCoreRequest(s, id, &old))
		browserCoreCode(t, err, "unauthorized")
	})
}

func TestBrowserSignOutRevokesOtherProjectWithoutItsCookie(t *testing.T) {
	s := browserSwitchFixture(t)
	id, next := strings.Repeat("a", 32), strings.Repeat("b", 32)
	_, source := browserSwitchLogin(t, s, "project", id, true)
	_, dest, err := s.SwitchBrowserSession(browserSwitchRequest(s, "project", id, source), "read", next)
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
	r.Header.Set(BrowserLoginHeader, "any")
	offered := strings.Repeat("c", 32)
	got, _, err := s.SwitchBrowserSession(r, "read", offered)
	if err != nil || got.SessionID != offered {
		t.Fatal("reused a revoked session", err)
	}
}
