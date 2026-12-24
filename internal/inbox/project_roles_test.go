package inbox_test

import (
	"encoding/json"
	"fmt"
	"github.com/benhook1013/FireController/internal/inbox"
	"github.com/benhook1013/FireController/internal/jobs"
	"net/http"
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
