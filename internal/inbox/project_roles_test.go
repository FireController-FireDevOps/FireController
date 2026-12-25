package inbox_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestProjectRoleAddressesPreserveNativeReceiptAndScope(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	call := func(method, project, path, token, actor, key string, body any, want int) map[string]any {
		t.Helper()
		w := f.request(method, f.path(project, path), token, actor, key, body)
		if w.Code != want {
			t.Fatalf("%s %s = %d: %s", method, path, w.Code, w.Body.String())
		}
		var o map[string]any
		if json.Unmarshal(w.Body.Bytes(), &o) != nil {
			t.Fatal(w.Body.String())
		}
		return o
	}
	set := func(role, worker, key string, rev int64, want int) map[string]any {
		return call(http.MethodPut, f.a, "roles/"+role, f.clientA, f.sender, key, map[string]any{"expected_revision": rev, "worker_id": worker}, want)
	}
	send := func(to, key string, want int) map[string]any {
		return call(http.MethodPost, f.a, "messages", f.clientA, f.sender, key, map[string]any{"recipient_worker_id": to, "body": "test address"}, want)
	}
	send("role:contact", "vacant", 409)
	set("contact", f.bRecipient, "foreign", 0, 404)
	call(http.MethodPut, f.a, "roles/contact", f.readonly, f.sender, "readonly", map[string]any{"expected_revision": 0, "worker_id": f.recipient}, 403)
	set("contact", f.recipient, "first", 0, 200)
	first := send("role:contact", "same-key", 201)
	if first["recipient_worker_id"] != f.recipient {
		t.Fatal(first)
	}
	set("contact", f.sender, "move", 1, 200)
	replay := send("role:contact", "same-key", 201)
	if replay["id"] != first["id"] || replay["recipient_worker_id"] != f.recipient {
		t.Fatalf("receipt re-resolved: %v / %v", first, replay)
	}
	if got := send("role:contact", "new-key", 201); got["recipient_worker_id"] != f.sender {
		t.Fatal(got)
	}
	// The original worker must be able to read and acknowledge the native
	// delivery after the indirect address has been assigned elsewhere.
	id, ok := first["id"].(string)
	if !ok || id == "" {
		t.Fatal(first)
	}
	checkDelivery := func(seen, acknowledged bool, revision float64) {
		t.Helper()
		got := call(http.MethodGet, f.a, "messages/"+id+"/delivery?include_workflow=true", f.clientA, f.recipient, "", nil, 200)
		if got["id"] != id || got["sender_worker_id"] != f.sender || got["recipient_worker_id"] != f.recipient ||
			got["seen"] != seen || got["acknowledged"] != acknowledged || got["receipt_revision"] != revision {
			t.Fatalf("indirect delivery lost its resolved recipient or native evidence: %v", got)
		}
	}
	checkDelivery(false, false, 1)
	call(http.MethodPost, f.a, "messages/"+id+"/ack", f.clientA, f.sender, "wrong-recipient-ack", struct{}{}, 403)
	ack := f.transition(f.a, f.clientA, f.recipient, id, "ack", "original-recipient-ack")
	if ack.ID != id || ack.Outcome != "acknowledged" {
		t.Fatal(ack)
	}
	checkDelivery(true, true, 2)
	if got := send(f.recipient, "direct", 201); got["recipient_worker_id"] != nil {
		t.Fatal("direct receipt changed")
	}
	var n int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM inbox_worker_creation WHERE message_sequence IN (SELECT sequence FROM inbox_messages WHERE project_id=?)", f.a).Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	list := call(http.MethodGet, f.a, "roles", f.clientA, f.sender, "", nil, 200)
	if list["project_id"] != f.a {
		t.Fatal(list)
	}
	h := call(http.MethodGet, f.a, "roles/contact/history?limit=1", f.clientA, f.sender, "", nil, 200)
	cursor, ok := h["cursor"].(string)
	if !ok || cursor == "" || h["has_more"] != true {
		t.Fatal(h)
	}
	call(http.MethodGet, f.a, "roles/contact/history?limit=1&cursor="+url.QueryEscape(cursor), f.clientA, f.sender, "", nil, 200)
	call(http.MethodGet, f.a, "roles/other/history?limit=1&cursor="+url.QueryEscape(cursor), f.clientA, f.sender, "", nil, 400)
	call(http.MethodGet, f.b, "roles", f.clientA, f.sender, "", nil, 403)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec("INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at) VALUES(?,'job_roles','T','',?,'active',1,'2026-12-05T00:00:00Z','2026-12-05T00:00:00Z')", f.a, f.recipient); err != nil {
		t.Fatal(err)
	}
	if got := send("job:job_roles", "job-address", 201); got["recipient_worker_id"] != f.recipient {
		t.Fatal(got)
	}
	send("job:missing", "unknown-job", 404)
	set("contact", "", "vacate", 2, 200)
	send("role:contact", "vacated", 409)
}

func TestProjectRoleLimitCountsVacantNames(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	set := func(role, worker, key string, rev int64, want int) string {
		t.Helper()
		out := f.request(http.MethodPut, f.path(f.a, "roles/"+role), f.clientA, f.sender, key, map[string]any{"expected_revision": rev, "worker_id": worker})
		if out.Code != want {
			t.Fatalf("%s: got %d want %d: %s", role, out.Code, want, out.Body.String())
		}
		return out.Body.String()
	}
	for i := 0; i < 64; i++ {
		name := fmt.Sprintf("slot-%02d", i)
		set(name, f.recipient, "create-"+name, 0, 200)
	}
	set("slot-00", "", "vacate", 1, 200)
	body := set("extra-role", f.recipient, "new-name", 0, 409)
	if !strings.Contains(body, "role_limit") || !strings.Contains(body, "reuse an existing role name") || !strings.Contains(body, "Vacating a role does not free its name") {
		t.Fatal(body)
	}
	set("slot-00", f.sender, "reuse", 2, 200)
	var count int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM project_roles WHERE project_id=?", f.a).Scan(&count); err != nil || count != 64 {
		t.Fatal(count, err)
	}
}

func TestRoleHistoryBoundedCursorRetainsExactScopeAndLegacy(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	create := func(project, name string, repository int64) string {
		t.Helper()
		tx, err := f.store.DB().BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(t.Context(), "INSERT INTO projects(id,name,github_repository_id,repository) VALUES(?,?,?,?)", project, name, repository, fmt.Sprintf("synthetic/role-cursor-%d", repository)); err != nil {
			t.Fatal(err)
		}
		handle, err := core.AssignProjectHandle(t.Context(), tx, project, name, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(t.Context(), "INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", project, "worker-cursor", "Worker"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		for i, holder := range []string{"worker-cursor", ""} {
			decode(t, f.request(http.MethodPut, f.path(handle, "roles/contact"), f.admin, "worker-cursor", fmt.Sprintf("set-%d", i), map[string]any{"expected_revision": i, "worker_id": holder}), 200, nil)
		}
		return handle
	}
	project := "retained-role:" + strings.Repeat("p", 3400)
	handle := create(project, "Wide role history", 707)
	other := create(project+"-other", "Other wide role history", 708)
	// A legal short ID resembling the compact binding must not share its cursor.
	alias := create(fmt.Sprintf("inbox-role-project-sha256:%x", sha256.Sum256([]byte(project))), "Digest lookalike", 709)
	pageAt := func(h, role, cursor string) inbox.RoleHistoryPage {
		t.Helper()
		var page inbox.RoleHistoryPage
		path := f.path(h, "roles/"+role+"/history?limit=1")
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		decode(t, f.request(http.MethodGet, path, f.admin, "", "", nil), 200, &page)
		return page
	}
	first := pageAt(handle, "contact", "")
	if len(first.Items) != 1 || first.Items[0].Revision != 2 || !first.HasMore || first.Cursor == "" || len(first.Cursor) > 4096 {
		t.Fatalf("unbounded or incorrect cursor: size=%d", len(first.Cursor))
	}
	second := pageAt(handle, "contact", first.Cursor)
	if len(second.Items) != 1 || second.Items[0].Revision != 1 || second.HasMore || second.Cursor != "" {
		t.Fatal(second)
	}
	for _, target := range []struct{ handle, role string }{{other, "contact"}, {alias, "contact"}, {handle, "other"}} {
		errorCode(t, f.request(http.MethodGet, f.path(target.handle, "roles/"+target.role+"/history?limit=1&cursor="+url.QueryEscape(first.Cursor)), f.admin, "", "", nil), 400, "validation_failed")
	}
	// Even another authorized principal for this project cannot use the cursor.
	otherToken := "synthetic-other-role-history-reader"
	f.grant(handle, otherToken, []string{"read"})
	errorCode(t, f.request(http.MethodGet, f.path(handle, "roles/contact/history?limit=1&cursor="+url.QueryEscape(first.Cursor)), otherToken, "", "", nil), 400, "validation_failed")
	// A previously issued, still parser-sized raw cursor must remain usable.
	mediumID := strings.Repeat("m", 200)
	medium := create(mediumID, "Legacy role history", 710)
	req := httptest.NewRequest(http.MethodGet, f.path(medium, "roles/contact/history"), nil)
	req.SetPathValue("project_id", medium)
	req.Header.Set("Authorization", "Bearer "+f.admin)
	scope, err := f.store.Scope(req, "read")
	if err != nil || scope.ProjectID != mediumID {
		t.Fatal("retained scope unavailable", err)
	}
	legacy := f.store.Cursor(scope, "project.role.history:contact", "2")
	last := pageAt(medium, "contact", legacy)
	if len(last.Items) != 1 || last.Items[0].Revision != 1 || last.HasMore {
		t.Fatal(last)
	}
}
