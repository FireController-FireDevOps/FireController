package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestBrowserProjectSwitchHTTPOptInLegacyIsolationAndNoEffects(t *testing.T) {
	f := setup(t)
	create := func(handle, repository string) string {
		t.Helper()
		body := fmt.Sprintf(`{"name":"Shared project","handle":%q,"repository":%q}`, handle, repository)
		return require(t, request(f.handler, "POST", "/api/v1/projects", f.admin, core.NewID("key"), "", body), 200)["id"].(string)
	}
	project, other := create("one", "owner/one"), create("two", "owner/two")
	worker := f.worker(t, project, "Source-only worker")
	token := "synthetic-switching-native-token-1234567"
	credential := f.grant(t, project, token, true)
	if _, err := f.store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES(?,?,1,0,0)`, credential, other); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"localhost", "preview.example"} {
		t.Run(host, func(t *testing.T) {
			id, nextID := strings.Repeat("a", 32), strings.Repeat("b", 32)
			var legacyCookies []*http.Cookie
			for _, flag := range []string{"", `,"project_switching":false`} {
				w := browserRequest(f, "POST", "/api/v1/projects/"+project+"/browser-session", token, "", `{"session_id":"`+id+`"`+flag+`}`, host)
				out := require(t, w, 200)
				if len(out) != 6 || out["projects"] != nil {
					t.Fatal("non-opt-in response changed")
				}
				legacyCookies = append(legacyCookies, w.Result().Cookies()[0])
			}
			w := browserRequest(f, "POST", "/api/v1/projects/"+project+"/browser-session", token, "", `{"session_id":"`+id+`","project_switching":true}`, host)
			out := require(t, w, 200)
			expected := []any{
				map[string]any{"id": project, "handle": "one", "name": "Shared project"},
				map[string]any{"id": other, "handle": "two", "name": "Shared project"},
			}
			assertProjects := func(out map[string]any) {
				t.Helper()
				if !reflect.DeepEqual(out["projects"], expected) {
					t.Fatalf("wrong selectable projects: %#v", out["projects"])
				}
			}
			assertProjects(out)
			if len(out) != 7 {
				t.Fatal("unexpected opt-in response shape")
			}
			cookie := w.Result().Cookies()[0]
			events, receipts, providers := count(t, f.store, "events"), count(t, f.store, "receipts"), f.calls.Load()
			origin := "https://" + host
			if host == "localhost" {
				origin = "http://" + host
			}
			makeRequest := func(source, selector, body string, selected *http.Cookie) *http.Request {
				r := httptest.NewRequest("POST", "http://"+host+"/api/v1/projects/"+source+"/browser-session/switch", strings.NewReader(body))
				r.Header.Set("X-FC-Instance", f.store.InstanceID())
				r.Header.Set("X-FC-Browser-Session", selector)
				r.Header.Set("Origin", origin)
				r.AddCookie(selected)
				return r
			}
			body := `{"project_id":"` + other + `","session_id":"` + nextID + `"}`
			for _, legacy := range legacyCookies {
				refusal := httptest.NewRecorder()
				f.handler.ServeHTTP(refusal, makeRequest(project, id, body, legacy))
				require(t, refusal, 403)
				if len(refusal.Header().Values("Set-Cookie")) != 0 {
					t.Fatal("a non-opt-in request returned a cookie")
				}
			}
			r := makeRequest(project, id, body, cookie)
			r.Header.Set("X-FC-Worker", worker)
			w = httptest.NewRecorder()
			f.handler.ServeHTTP(w, r)
			switched := require(t, w, 200)
			if switched["project_id"] != other || switched["session_id"] != nextID || switched["expires_at"] != out["expires_at"] || switched["allow_writes"] != false || switched["can_edit_presentation"] != false {
				t.Fatal("switch response changed target ceilings, lifetime or original list")
			}
			assertProjects(switched)
			cookies := w.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name == cookie.Name || cookies[0].MaxAge <= 0 || cookies[0].MaxAge > 30*86400 || cookies[0].Secure != (host != "localhost") || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" || cookies[0].Domain != "" {
				t.Fatal("switch weakened cookie security or deleted source")
			}
			targetCookie := cookies[0]
			if strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), targetCookie.Value) {
				t.Fatal("switch exposed credential material")
			}
			for _, source := range []struct {
				project, selector string
				cookie            *http.Cookie
			}{{project, id, cookie}, {other, nextID, targetCookie}} {
				current := require(t, browserRequest(f, "GET", "/api/v1/projects/"+source.project+"/browser-session", "", source.selector, "", host, source.cookie), 200)
				assertProjects(current)
			}
			require(t, browserRequest(f, "GET", "/api/v1/projects/"+other, "", id, "", host, cookie, targetCookie), 403)
			require(t, browserRequest(f, "GET", "/api/v1/projects/"+project, "", nextID, "", host, cookie, targetCookie), 403)
			r = makeRequest(other, nextID, `{}`, targetCookie)
			r.URL.Path = "/api/v1/projects/" + other + "/browser-session/renew"
			w = httptest.NewRecorder()
			f.handler.ServeHTTP(w, r)
			renewed := require(t, w, 200)
			assertProjects(renewed)
			if renewed["allow_writes"] != false {
				t.Fatal("renewal lost selected target ceiling/list")
			}
			// The former reader can switch back to the original writer without
			// gaining management, or carrying the source worker to the target.
			r = makeRequest(other, nextID, `{"project_id":"`+project+`","session_id":"`+strings.Repeat("c", 32)+`"}`, targetCookie)
			w = httptest.NewRecorder()
			f.handler.ServeHTTP(w, r)
			back := require(t, w, 200)
			if back["allow_writes"] != true || back["can_edit_presentation"] != false {
				t.Fatal("round trip did not retain original target ceiling")
			}
			if count(t, f.store, "events") != events || count(t, f.store, "receipts") != receipts || f.calls.Load() != providers {
				t.Fatal("switch changed durable domain state or called provider")
			}
		})
	}
}

func TestBrowserProjectSwitchHTTPStrictBodyOriginAuthenticationAndSelectors(t *testing.T) {
	f := setup(t)
	project, other := f.project(t, "owner/one"), f.project(t, "owner/two")
	id, nextID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	login := browserRequest(f, "POST", "/api/v1/projects/"+project+"/browser-session", f.admin, "", `{"session_id":"`+id+`","project_switching":true}`, "localhost")
	require(t, login, 200)
	cookie := login.Result().Cookies()[0]
	body := `{"project_id":"` + other + `","session_id":"` + nextID + `"}`
	makeRequest := func(body string) *http.Request {
		r := httptest.NewRequest("POST", "http://localhost/api/v1/projects/"+project+"/browser-session/switch", strings.NewReader(body))
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("X-FC-Instance", f.store.InstanceID())
		r.Header.Set("X-FC-Browser-Session", id)
		r.AddCookie(cookie)
		return r
	}
	for i, invalid := range []string{`null`, `[]`, `{}`, `{"project_id":"` + other + `"}`, `{"project_id":"` + other + `","session_id":"UPPERCASE"}`, `{"project_id":"` + other + `","session_id":"` + nextID + `","worker_id":"worker"}`, `{"project_id":"` + other + `","project_id":"` + other + `","session_id":"` + nextID + `"}`, body + ` {}`} {
		t.Run(fmt.Sprintf("body-%d", i), func(t *testing.T) {
			w := httptest.NewRecorder()
			f.handler.ServeHTTP(w, makeRequest(invalid))
			require(t, w, 400)
			if len(w.Result().Cookies()) != 0 {
				t.Fatal("invalid body altered cookie")
			}
		})
	}
	for _, kind := range []string{"missing-origin", "foreign-origin", "duplicate-origin", "cross-site", "bearer", "bearer-only", "selector-missing", "selector-duplicate", "cookie-missing", "cookie-duplicate", "cookie-tampered", "wrong-instance", "missing-instance", "foreign-source", "current-target", "unknown-target", "handle-target", "same-selector", "used-selector", "query"} {
		t.Run(kind, func(t *testing.T) {
			r := makeRequest(body)
			status := 401
			switch kind {
			case "missing-origin":
				r.Header.Del("Origin")
				status = 403
			case "foreign-origin":
				r.Header.Set("Origin", "https://foreign.example")
				status = 403
			case "duplicate-origin":
				r.Header.Add("Origin", "http://localhost")
				status = 403
			case "cross-site":
				r.Header.Set("Sec-Fetch-Site", "cross-site")
				status = 403
			case "bearer", "bearer-only":
				r.Header.Set("Authorization", "Bearer "+f.admin)
				if kind == "bearer-only" {
					r.Header.Del("X-FC-Browser-Session")
				}
			case "selector-missing":
				r.Header.Del("X-FC-Browser-Session")
			case "selector-duplicate":
				r.Header.Add("X-FC-Browser-Session", id)
			case "cookie-missing":
				r.Header.Del("Cookie")
			case "cookie-duplicate":
				r.AddCookie(cookie)
			case "cookie-tampered":
				r.Header.Set("Cookie", cookie.Name+"=tampered")
			case "wrong-instance":
				r.Header.Set("X-FC-Instance", "foreign-instance")
				status = 409
			case "missing-instance":
				r.Header.Del("X-FC-Instance")
				status = 400
			case "foreign-source":
				r.URL.Path = "/api/v1/projects/" + other + "/browser-session/switch"
				status = 403
			case "current-target":
				r = makeRequest(`{"project_id":"` + project + `","session_id":"` + nextID + `"}`)
				status = 400
			case "unknown-target":
				r = makeRequest(`{"project_id":"foreign-project","session_id":"` + nextID + `"}`)
				status = 403
			case "handle-target":
				handle, err := f.store.ProjectHandle(t.Context(), other)
				if err != nil {
					t.Fatal(err)
				}
				r = makeRequest(`{"project_id":"` + handle + `","session_id":"` + nextID + `"}`)
				status = 403
			case "same-selector":
				r = makeRequest(`{"project_id":"` + other + `","session_id":"` + id + `"}`)
				status = 400
			case "used-selector":
				r.AddCookie(&http.Cookie{Name: "fc-local-browser-" + nextID, Value: "already-used"})
				status = 409
			case "query":
				r.URL.RawQuery = "extra=1"
				status = 400
			}
			w := httptest.NewRecorder()
			f.handler.ServeHTTP(w, r)
			require(t, w, status)
			if len(w.Result().Cookies()) != 0 {
				t.Fatal("denied switch altered cookies")
			}
		})
	}
	for _, value := range []string{`null`, `"true"`, `1`, `[]`, `{}`} {
		w := browserRequest(f, "POST", "/api/v1/projects/"+project+"/browser-session", f.admin, "", `{"session_id":"`+id+`","project_switching":`+value+`}`, "localhost")
		require(t, w, 400)
	}
}

// A browser signs in once: a tab without its own selector adopts the existing
// sign-in for any project it froze, and an explicit sign-out ends every tab.
func TestBrowserSignInIsSharedByTabsAndSignOutEndsAll(t *testing.T) {
	f := setup(t)
	project, other, foreign := f.project(t, "owner/one"), f.project(t, "owner/two"), "project_unknown"
	token := "synthetic-shared-sign-in-token-1234567"
	credential := f.grant(t, project, token, true)
	if _, err := f.store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES(?,?,1,0,0)`, credential, other); err != nil {
		t.Fatal(err)
	}
	host, origin := "preview.example", "https://preview.example"
	first, second, third := strings.Repeat("a", 32), strings.Repeat("c", 32), strings.Repeat("d", 32)
	w := browserRequest(f, "POST", "/api/v1/projects/"+project+"/browser-session", token, "", `{"session_id":"`+first+`","project_switching":true}`, host)
	signIn := require(t, w, 200)
	login := w.Result().Cookies()[0]
	adopt := func(path, id string, origin string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "https://"+host+path, strings.NewReader(`{"session_id":"`+id+`"}`))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		return w
	}
	require(t, adopt("/api/v1/browser-session/adopt", second, origin), 401)
	require(t, adopt("/api/v1/browser-session/adopt", second, "", login), 403)
	require(t, adopt("/api/v1/browser-session/adopt", second, "https://evil.example", login), 403)
	require(t, adopt("/api/v1/projects/"+foreign+"/browser-session/adopt", second, origin, login), 403)
	w = adopt("/api/v1/projects/"+other+"/browser-session/adopt", second, origin, login)
	adopted := require(t, w, 200)
	if adopted["project_id"] != other || adopted["session_id"] != second || adopted["expires_at"] != signIn["expires_at"] || adopted["allow_writes"] != false {
		t.Fatal("adoption changed the project ceiling or extended the sign-in")
	}
	tab := w.Result().Cookies()[len(w.Result().Cookies())-1]
	require(t, browserRequest(f, "GET", "/api/v1/projects/"+other, "", second, "", host, login, tab), 200)
	w = adopt("/api/v1/browser-session/adopt", third, origin, login, tab)
	if require(t, w, 200)["project_id"] != project {
		t.Fatal("root adoption did not open the signed-in project")
	}

	// Closing one tab leaves the others; signing out ends them all.
	r := httptest.NewRequest("DELETE", "https://"+host+"/api/v1/projects/"+other+"/browser-session", strings.NewReader(`{}`))
	r.Header.Set("X-FC-Browser-Session", second)
	r.AddCookie(login)
	r.AddCookie(tab)
	w = httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if require(t, w, 200); len(w.Result().Cookies()) != 1 {
		t.Fatal("closing one tab expired other sessions")
	}
	r = httptest.NewRequest("DELETE", "https://"+host+"/api/v1/projects/"+other+"/browser-session", strings.NewReader(`{"all_sessions":true}`))
	r.Header.Set("X-FC-Browser-Session", second)
	r.AddCookie(login)
	r.AddCookie(tab)
	w = httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	require(t, w, 200)
	expired := map[string]bool{}
	for _, cookie := range w.Result().Cookies() {
		expired[cookie.Name] = cookie.MaxAge < 0
	}
	if !expired[login.Name] || !expired[tab.Name] {
		t.Fatalf("sign-out left sessions: %v", expired)
	}
}

// Leaving a project ends nothing, so its session has to be found again, shared
// and ended by Sign out, and never handed to a tab of another login.
func TestBrowserTabsShareOneSessionPerLoginAndProject(t *testing.T) {
	f := setup(t)
	project, other := f.project(t, "owner/one"), f.project(t, "owner/two")
	server := httptest.NewServer(f.handler)
	defer server.Close()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	address, _ := url.Parse(server.URL)
	next := 0
	fresh := func() string { next++; return fmt.Sprintf(`{"session_id":"%032x"}`, next) }
	send := func(method, path, tab, login, token, body string, status int) (string, string) {
		t.Helper()
		r, _ := http.NewRequest(method, server.URL+"/api/v1/projects/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", server.URL)
		r.Header.Set("X-FC-Instance", f.store.InstanceID())
		for name, value := range map[string]string{"X-FC-Browser-Session": tab, core.BrowserLoginHeader: login, "Authorization": token} {
			if value != "" {
				r.Header.Set(name, value)
			}
		}
		answer, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer answer.Body.Close()
		var value struct {
			SessionID string `json:"session_id"`
		}
		_ = json.NewDecoder(answer.Body).Decode(&value)
		if answer.StatusCode != status {
			t.Fatalf("%s %s: %d, not %d", method, path, answer.StatusCode, status)
		}
		return value.SessionID, answer.Header.Get(core.BrowserLoginHeader)
	}
	signIn := func(token string) (credential, tab, login string) {
		t.Helper()
		credential = f.grant(t, project, token, true)
		if _, err := f.store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES(?,?,1,1,0)`, credential, other); err != nil {
			t.Fatal(err)
		}
		tab, login = send("POST", project+"/browser-session", "", "", "Bearer "+token, strings.Replace(fresh(), "}", `,"project_switching":true}`, 1), 200)
		return credential, tab, login
	}
	adopt := func(login string) (string, string) {
		t.Helper()
		return send("POST", other+"/browser-session/adopt", "", login, "", fresh(), 200)
	}
	credential, first, mine := signIn("synthetic-first-login-token-1234567")
	if len(mine) != 32 {
		t.Fatal("the answer doesn't name its login", mine)
	}
	left, _ := adopt(mine)
	for range 20 {
		if again, _ := adopt("any"); again != left {
			t.Fatal("the project's open session was not shared")
		}
		if tab, _ := send("POST", project+"/browser-session/switch", first, mine, "", strings.Replace(fresh(), "}", `,"project_id":"`+other+`"}`, 1), 200); tab != left {
			t.Fatal("switching added a session")
		}
	}
	if cookies := jar.Cookies(address); len(cookies) != 2 {
		t.Fatal("moving between two projects piled up cookies", len(cookies))
	}
	_, second, theirs := signIn("synthetic-second-login-token-123456")
	if theirs == mine {
		t.Fatal("two logins look the same")
	}
	if tab, login := adopt(mine); tab != left || login != mine {
		t.Fatal("a tab lost its own login's session")
	}
	if tab, login := adopt(theirs); tab == left || login != theirs {
		t.Fatal("a tab got another login's session")
	}
	// A page from before this rule still gets the new session that it asks for.
	if tab, _ := adopt(""); tab != fmt.Sprintf("%032x", next) {
		t.Fatal("an older page got a session it didn't name")
	}
	// Signing out in one tab ends every project's session, open or left.
	saved := jar.Cookies(address)
	send("DELETE", project+"/browser-session", second, "", "", `{"all_sessions":true}`, 200)
	if cookies := jar.Cookies(address); len(cookies) != 0 {
		t.Fatal("sign-out left cookies", len(cookies))
	}
	send("GET", project+"/browser-session", first, "", "", "", 401)
	send("GET", other+"/browser-session", left, "", "", "", 401)
	for _, login := range []string{mine, theirs, "any"} {
		send("POST", other+"/browser-session/adopt", "", login, "", fresh(), 401)
	}
	// Saved copies of the cookies don't bring the sign-ins back.
	jar.SetCookies(address, saved)
	send("GET", project+"/browser-session", first, "", "", "", 401)
	send("GET", other+"/browser-session", left, "", "", "", 401)
	for _, login := range []string{mine, theirs, "any"} {
		send("POST", other+"/browser-session/adopt", "", login, "", fresh(), 401)
	}
	// A login that was taken away stays out, even beside another valid one.
	credential, _, mine = signIn("synthetic-third-login-token-1234567")
	_, _, theirs = signIn("synthetic-fourth-login-token-123456")
	if _, err := f.store.DB().Exec(`UPDATE credentials SET revoked=1 WHERE id=?`, credential); err != nil {
		t.Fatal(err)
	}
	send("POST", other+"/browser-session/adopt", "", mine, "", fresh(), 401)
	if _, login := adopt(theirs); login != theirs {
		t.Fatal("the second login was lost too")
	}
}
