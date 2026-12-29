package server_test

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// The worker page's role controls send these writes with the sign-in's cookie.
func TestBrowserSessionChangesRolesWithProjectWrite(t *testing.T) {
	f, project, actor, worker := retirementFixture(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	reader, writer, revoked := "synthetic-role-browser-read-token-12345678", "synthetic-role-browser-write-token-1234567", "synthetic-role-browser-lost-token-12345678"
	f.grant(t, project, reader, false)
	f.grant(t, project, writer, true)
	revokedGrant := f.grant(t, project, revoked, true)
	base := "/api/v1/projects/" + project
	role, brief := base+"/roles/release-owner", base+"/workers/"+worker+"/role-brief"
	roleBody := `{"expected_revision":0,"worker_id":"` + worker + `"}`
	briefBody := `{"expected_revision":0,"body":"Owns releases."}`

	readerID, writerID, revokedID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	login := browserRequest(f, "POST", base+"/browser-session", reader, "", `{"session_id":"`+readerID+`"}`, "localhost")
	if view := require(t, login, 200); view["allow_writes"] != false {
		t.Fatal("a read-only login gained write access")
	}
	readerCookie := login.Result().Cookies()[0]
	writerCookie := browserActionsLogin(t, f, project, writer, writerID, false)
	revokedCookie := browserActionsLogin(t, f, project, revoked, revokedID, false)
	if _, err := f.store.DB().Exec(`UPDATE grants SET can_write=0 WHERE credential_id=?`, revokedGrant); err != nil {
		t.Fatal(err)
	}

	for _, change := range []struct{ name, path, body string }{{"role", role, roleBody}, {"brief", brief, briefBody}} {
		require(t, serveBrowserAction(f, browserActionRequest(f, "PUT", change.path, readerID, readerCookie, actor, "reader-"+change.name, change.body)), 403)
		require(t, serveBrowserAction(f, browserActionRequest(f, "PUT", change.path, revokedID, revokedCookie, actor, "revoked-"+change.name, change.body)), 403)
		foreign := browserActionRequest(f, "PUT", change.path, writerID, writerCookie, actor, "foreign-"+change.name, change.body)
		foreign.Header.Set("Origin", "https://example.invalid")
		require(t, serveBrowserAction(f, foreign), 403)
	}
	if view := require(t, serveBrowserAction(f, browserActionRequest(f, "GET", brief, writerID, writerCookie, "", "", "")), 200); view["revision"] != float64(0) {
		t.Fatalf("a refused change was stored: %#v", view)
	}

	if view := require(t, serveBrowserAction(f, browserActionRequest(f, "PUT", role, writerID, writerCookie, actor, "writer-role", roleBody)), 200); view["worker_id"] != worker || view["revision"] != float64(1) {
		t.Fatalf("role change: %#v", view)
	}
	require(t, serveBrowserAction(f, browserActionRequest(f, "PUT", brief, writerID, writerCookie, actor, "writer-brief", briefBody)), 200)
	if view := require(t, serveBrowserAction(f, browserActionRequest(f, "GET", brief, readerID, readerCookie, "", "", "")), 200); view["body"] != "Owns releases." {
		t.Fatalf("role brief: %#v", view)
	}

	// Nothing else about a worker opened up for the sign-in.
	for _, tail := range []string{"/pause", "/primary-job", "/wake-location"} {
		require(t, serveBrowserAction(f, browserActionRequest(f, "PUT", base+"/workers/"+worker+tail, writerID, writerCookie, actor, "writer"+tail[1:], `{}`)), 403)
	}
}
