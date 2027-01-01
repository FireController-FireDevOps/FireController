package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func renewTab(f *fixture, path, id string, c *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "http://localhost"+path+"/renew", strings.NewReader("{}"))
	r.Header.Set("Origin", "http://localhost")
	r.Header.Set("X-FC-Instance", f.store.InstanceID())
	r.Header.Set("X-FC-Browser-Session", id)
	r.AddCookie(c)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func TestBrowserSignOutWinsAgainstLateRenewals(t *testing.T) {
	f := setup(t)
	p := f.project(t, "owner/one")
	path := "/api/v1/projects/" + p + "/browser-session"
	id, other := strings.Repeat("a", 32), strings.Repeat("b", 32)
	login := func(id string) *http.Cookie {
		return browserLoginCapabilities(t, f, p, f.admin, id, "localhost", true, true)
	}
	original, second, anotherDevice := login(id), login(other), login(id)
	// Hold two responses until after sign-out. This is the worst ordering:
	// each renewal already passed authorization and both cookies arrive late.
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- renewTab(f, path, id, original) }()
	}
	a, b := <-responses, <-responses
	require(t, a, 200)
	require(t, b, 200)
	require(t, browserRequest(f, "DELETE", path, "", id, `{"all_sessions":true}`, "localhost", original, second), 200)
	check := func() {
		for _, c := range []*http.Cookie{original, a.Result().Cookies()[0], b.Result().Cookies()[0]} {
			require(t, browserRequest(f, "GET", path, "", id, "", "localhost", c), 401)
			require(t, renewTab(f, path, id, c), 401)
		}
		require(t, browserRequest(f, "GET", path, "", other, "", "localhost", second), 401)
		require(t, browserRequest(f, "GET", path, "", id, "", "localhost", anotherDevice), 200)
	}
	check()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	if f.store, err = core.Open(context.Background(), f.dir); err != nil {
		t.Fatal(err)
	}
	f.handler = server.New(f.store)
	check()
}

func TestBrowserRenewalStopsAtNinetyDays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t)
		p := f.project(t, "owner/one")
		path := "/api/v1/projects/" + p + "/browser-session"
		id := strings.Repeat("a", 32)
		cookie := browserLoginCapabilities(t, f, p, f.admin, id, "localhost", true, true)
		limit := time.Now().Add(90 * 24 * time.Hour)
		for time.Until(limit) > 12*time.Hour {
			time.Sleep(12 * time.Hour)
			w := renewTab(f, path, id, cookie)
			require(t, w, 200)
			cookie = w.Result().Cookies()[0]
		}
		if !cookie.Expires.Equal(limit) || cookie.MaxAge != 43200 {
			t.Fatalf("renewal at day 89.5 expires at %v, want %v", cookie.Expires, limit)
		}
		time.Sleep(time.Until(limit))
		require(t, renewTab(f, path, id, cookie), 401)
		require(t, browserRequest(f, "GET", path, "", id, "", "localhost", cookie), 401)
	})
}

// Losing the cookies on a failed write would also lose the IDs needed to retry.
func TestBrowserSignOutCommitsBeforeClearingCookies(t *testing.T) {
	f := setup(t)
	p := f.project(t, "owner/one")
	path := "/api/v1/projects/" + p + "/browser-session"
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	one := browserLoginCapabilities(t, f, p, f.admin, a, "localhost", true, true)
	two := browserLoginCapabilities(t, f, p, f.admin, b, "localhost", true, true)
	exec := func(statement string) {
		t.Helper()
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER fail_second BEFORE INSERT ON browser_revocations
 WHEN EXISTS (SELECT 1 FROM browser_revocations)
 BEGIN SELECT RAISE(ABORT,'second family'); END`)
	signOut := func() *httptest.ResponseRecorder {
		return browserRequest(f, "DELETE", path, "", a, `{"all_sessions":true}`, "localhost", one, two)
	}
	failure := signOut()
	require(t, failure, 500)
	if len(failure.Result().Cookies()) != 0 {
		t.Fatal("cookies cleared before commit")
	}
	require(t, browserRequest(f, "GET", path, "", a, "", "localhost", one), 200)
	require(t, browserRequest(f, "GET", path, "", b, "", "localhost", two), 200)
	exec("DROP TRIGGER fail_second")
	require(t, signOut(), 200)
	require(t, signOut(), 200)
	require(t, browserRequest(f, "GET", path, "", a, "", "localhost", one), 401)
	require(t, browserRequest(f, "GET", path, "", b, "", "localhost", two), 401)
}
