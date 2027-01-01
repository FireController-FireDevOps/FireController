package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Exercise renewal and switch cookie responses independently of routing.
func TestBrowserSessionRenewalAndSwitchResponseCookies(t *testing.T) {
	t.Run("renew replaces selected cookie only", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testBrowserSessionResponseCookies(t, true)
		})
	})
	t.Run("switch preserves all live siblings at capacity", func(t *testing.T) {
		testBrowserSessionResponseCookies(t, false)
	})
}

func testBrowserSessionResponseCookies(t *testing.T, renew bool) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	token, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(t.Context(), `
		INSERT INTO projects(id,name,github_repository_id,repository)
		VALUES ('source','Source',1,'owner/source'),('target','Target',2,'owner/target');
		INSERT INTO project_handles(project_id,handle) VALUES ('source','source'),('target','target');
	`); err != nil {
		t.Fatal(err)
	}
	a := &api{store: store}
	request := func(method, project, suffix, selector, body string, cookies ...*http.Cookie) *http.Request {
		r := httptest.NewRequest(method, "http://localhost/api/v1/projects/"+project+"/browser-session"+suffix, strings.NewReader(body))
		r.SetPathValue("project_id", project)
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("X-FC-Instance", store.InstanceID())
		if selector != "" {
			r.Header.Set("X-FC-Browser-Session", selector)
		}
		for _, c := range cookies {
			r.AddCookie(c)
		}
		return r
	}
	serve := func(t *testing.T, handler http.HandlerFunc, r *http.Request) (*httptest.ResponseRecorder, core.BrowserSession) {
		t.Helper()
		w := httptest.NewRecorder()
		handler(w, r)
		var out core.BrowserSession
		if w.Code != http.StatusOK {
			t.Fatalf("unexpected handler response: %d %s", w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return w, out
	}
	login := func(t *testing.T, selector string, switching bool) *http.Cookie {
		t.Helper()
		body := fmt.Sprintf(`{"session_id":%q,"project_switching":%t}`, selector, switching)
		r := request(http.MethodPost, "source", "", "", body)
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		w, _ := serve(t, a.createBrowserSession, r)
		cookies := w.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("login issued %d cookies; want one", len(cookies))
		}
		return cookies[0]
	}
	checkCookie := func(t *testing.T, c *http.Cookie, session core.BrowserSession, selector, project string) {
		t.Helper()
		if session.SessionID != selector || session.ProjectID != project || session.InstanceID != store.InstanceID() ||
			c.Name != "fc-local-browser-"+selector || c.Value == "" || c.MaxAge <= 0 || !c.HttpOnly ||
			c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.Secure ||
			c.Expires.Format(time.RFC3339) != session.ExpiresAt {
			t.Fatal("response did not install the expected live, project-bound session cookie")
		}
		_, current := serve(t, a.currentBrowserSession, request(http.MethodGet, project, "", selector, "", c))
		if current.SessionID != selector || current.ProjectID != project || current.ExpiresAt != session.ExpiresAt {
			t.Fatal("issued cookie could not resume the advertised session")
		}
	}

	sourceID := strings.Repeat("f", 32)
	targetID := strings.Repeat("e", 32)
	source := login(t, sourceID, true)
	cookies := []*http.Cookie{source}
	for i := range 7 {
		c := login(t, fmt.Sprintf("%032x", i+1), false)
		cookies = append(cookies, c)
	}
	if renew {
		// The renewed cookie advances its idle expiry by the elapsed time.
		time.Sleep(2 * time.Second)
		w, out := serve(t, a.renewBrowserSession, request(http.MethodPost, "source", "/renew", sourceID, `{}`, cookies...))
		got := w.Result().Cookies()
		if len(w.Header().Values("Set-Cookie")) != 1 || len(got) != 1 {
			t.Fatal("renewal did not emit exactly one replacement cookie")
		}
		if got[0].Value == source.Value {
			t.Fatal("renewal must replace the cookie envelope")
		}
		if !got[0].Expires.Equal(source.Expires.Add(2*time.Second)) || got[0].MaxAge != source.MaxAge {
			t.Fatalf("renewal did not advance the idle expiry correctly: expiry %s, Max-Age %d; want %s, %d",
				got[0].Expires, got[0].MaxAge, source.Expires.Add(2*time.Second), source.MaxAge)
		}
		checkCookie(t, got[0], out, sourceID, "source")
	} else {
		body := fmt.Sprintf(`{"project_id":"target","session_id":%q}`, targetID)
		r := request(http.MethodPost, "source", "/switch", sourceID, body, cookies...)
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		jar.SetCookies(r.URL, cookies)
		if got := len(jar.Cookies(r.URL)); got != len(cookies) {
			t.Fatalf("switch started with %d cookies in jar; want %d", got, len(cookies))
		}
		refusal := httptest.NewRecorder()
		a.switchBrowserSession(refusal, r)
		if refusal.Code != http.StatusConflict {
			t.Fatalf("capacity returned %d, want conflict", refusal.Code)
		}
		if len(refusal.Header().Values("Set-Cookie")) != 0 {
			t.Fatal("capacity refusal changed the cookie jar")
		}
		// Model a sibling disconnect, then switch without evicting any
		// remaining tab. The resulting target must be usable.
		remaining := cookies[:len(cookies)-1]
		r = request(http.MethodPost, "source", "/switch", sourceID, body, remaining...)
		jar, err = cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		jar.SetCookies(r.URL, remaining)
		w, out := serve(t, a.switchBrowserSession, r)
		got := w.Result().Cookies()
		if len(got) != 1 || len(w.Header().Values("Set-Cookie")) != 1 {
			t.Fatal("switch with capacity did not emit exactly one target cookie")
		}
		checkCookie(t, got[0], out, targetID, "target")
		jar.SetCookies(r.URL, got)
		retained := make(map[string]string, len(cookies))
		for _, c := range jar.Cookies(r.URL) {
			retained[c.Name] = c.Value
		}
		if len(retained) != len(cookies) || retained[got[0].Name] != got[0].Value {
			t.Fatal("switch did not retain the target within the cookie limit")
		}
		for _, previous := range remaining {
			if retained[previous.Name] != previous.Value {
				t.Fatalf("switch changed a retained cookie: %s", previous.Name)
			}
		}
		sourceRequest := request(http.MethodGet, "source", "", sourceID, "")
		for _, c := range jar.Cookies(sourceRequest.URL) {
			sourceRequest.AddCookie(c)
		}
		_, current := serve(t, a.currentBrowserSession, sourceRequest)
		if current.SessionID != sourceID || current.ProjectID != "source" {
			t.Fatal("switch invalidated the source session")
		}
	}
}

// Confirm project-admin grant attenuation without credential or transport fixtures.
func TestConnectorGrantCreationManagementPolicy(t *testing.T) {
	t.Run("ordinary manager grant remains allowed", func(t *testing.T) {
		if err := validateNewConnectorManagement(false, 0, 1); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("worker binding admits its regular permission scope", func(t *testing.T) {
		if err := validateNewConnectorManagement(true, 0, 0); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("management requires the ordinary manager grant", func(t *testing.T) {
		requireConnectorManagementValidation(t, validateNewConnectorManagement(true, 0, 1))
	})
}

func TestConnectorGrantReplacementManagementPolicy(t *testing.T) {
	t.Run("preserves existing effective management", func(t *testing.T) {
		if err := validateNewConnectorManagement(true, 1, 1); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("permits reduction", func(t *testing.T) {
		if err := validateNewConnectorManagement(true, 1, 0); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("cannot add management to an existing binding", func(t *testing.T) {
		requireConnectorManagementValidation(t, validateNewConnectorManagement(true, 0, 1))
	})
}

func requireConnectorManagementValidation(t *testing.T, err error) {
	t.Helper()
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Status != http.StatusBadRequest || failure.Code != "validation_failed" {
		t.Fatalf("expected the management policy validation error, got %v", err)
	}
}
