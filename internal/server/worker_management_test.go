package server_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPrivateWorkerManagementCookieGateAndBoundedPresence(t *testing.T) {
	f, project, actor, target := retirementFixture(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + project
	writer, reader := "management-writer", "management-reader"
	f.grant(t, project, writer, true)
	f.grant(t, project, reader, false)
	id := strings.Repeat("a", 32)
	cookie := browserActionsLogin(t, f, project, writer, id, false)
	send := func(method, path, key, body string, want int) {
		t.Helper()
		require(t, serveBrowserAction(f, browserActionRequest(f, method, base+path, id, cookie, actor, key, body)), want)
	}
	send(http.MethodPost, "/workers", "create", `{"name":"Third worker"}`, 200)
	send(http.MethodPut, "/roles/contact", "role", `{"expected_revision":0,"worker_id":"`+target+`"}`, 200)
	send(http.MethodPut, "/workers/"+target+"/role-brief", "brief", `{"expected_revision":0,"body":"context"}`, 200)
	send(http.MethodPut, "/roles/contact", "stale", `{"expected_revision":0,"worker_id":""}`, 409)
	send(http.MethodPost, "/credentials", "not-allowed", `{}`, 403)
	path := base + "/workers/presence?worker_ids=" + url.QueryEscape(actor+","+target)
	require(t, request(f.handler, http.MethodGet, path, reader, "", actor, ""), 200)
	require(t, request(f.handler, http.MethodGet, base+"/workers/presence?worker_ids="+url.QueryEscape(actor+","+actor), reader, "", actor, ""), 400)
	require(t, request(f.handler, http.MethodGet, base+"/workers/presence?worker_ids=unknown", reader, "", actor, ""), 404)
	require(t, request(f.handler, http.MethodPut, base+"/roles/contact", reader, "reader-role", actor, `{"expected_revision":1,"worker_id":""}`), 403)
}
