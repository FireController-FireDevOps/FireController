package inbox_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

// Roles: set, move, vacate and history; messages addressed to a role, the
// project coordinator or a job reach the current holder or assignee; vacant
// roles refuse; a retired holder leaves the role visibly vacant and the
// coordinator is told.
func TestRolesRouteMessagesAndSurviveRetirement(t *testing.T) {
	f := setup(t)
	set := func(role, worker string, revision int64, key string, want int) map[string]any {
		t.Helper()
		w := f.request(http.MethodPut, f.path(f.a, "roles/"+role), f.clientA, f.sender, key, map[string]any{"expected_revision": revision, "worker_id": worker})
		if w.Code != want {
			t.Fatal(role, w.Code, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	send := func(to, key string, want int) map[string]any {
		t.Helper()
		w := f.request(http.MethodPost, f.path(f.a, "messages"), f.clientA, f.sender, key, map[string]any{"recipient_worker_id": to, "body": "hello " + to})
		if w.Code != want {
			t.Fatal(to, w.Code, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	// No coordinator yet: the address refuses and nothing is sent.
	send("coordinator", "to-coordinator-none", http.StatusConflict)
	if got := set("coordinator", f.recipient, 0, "coordinator-1", http.StatusOK); got["state"] != "held" || got["revision"] != float64(1) {
		t.Fatal("set coordinator", got)
	}
	set("coordinator", f.recipient, 0, "coordinator-stale", http.StatusConflict)
	if got := send("coordinator", "to-coordinator", http.StatusCreated); got["recipient_worker_id"] != f.recipient {
		t.Fatal("the address did not reach the coordinator", got)
	}
	first := send("role:coordinator", "to-role", http.StatusCreated)
	if first["recipient_worker_id"] != f.recipient {
		t.Fatal("role address did not reach its holder", first)
	}
	// Neither old address is an alias for the coordinator. Contact is an ordinary role.
	send("project", "to-project", http.StatusNotFound)
	send("role:contact", "to-vacant-contact", http.StatusConflict)
	contact := f.create(f.path(f.a, "workers"), map[string]any{"worker_type": "permanent", "name": "Contact"}, "")
	set("contact", contact, 0, "contact-1", http.StatusOK)
	if got := send("role:contact", "to-contact", http.StatusCreated); got["recipient_worker_id"] != contact {
		t.Fatal("contact did not reach its own holder", got)
	}
	if got := send(f.recipient, "to-worker", http.StatusCreated); got["recipient_worker_id"] != nil {
		t.Fatal("direct send named a resolved worker", got)
	}
	// Moving the role is one change; history keeps both, newest first.
	set("coordinator", f.sender, 1, "coordinator-2", http.StatusOK)
	if got := send("coordinator", "to-coordinator-moved", http.StatusCreated); got["recipient_worker_id"] != f.sender {
		t.Fatal("moved role did not follow", got)
	}
	// An indirect address changes future routing but never the native delivery
	// already owned by its original resolved recipient.
	id, ok := first["id"].(string)
	if !ok || id == "" {
		t.Fatal(first)
	}
	checkDelivery := func(seen, acknowledged bool, revision int) {
		t.Helper()
		var got map[string]any
		decode(t, f.request(http.MethodGet, f.path(f.a, "messages/"+id+"/delivery"), f.clientA, f.recipient, "", nil), http.StatusOK, &got)
		if got["id"] != id || got["sender_worker_id"] != f.sender || got["recipient_worker_id"] != f.recipient ||
			got["seen"] != seen || got["acknowledged"] != acknowledged {
			t.Fatalf("indirect delivery lost its resolved recipient or native evidence: %v", got)
		}
		// Canonical delivery has no workflow/revision wire opt-in. Check the
		// native revision in the original recipient's persisted receipt.
		var storedRevision int
		if err := f.store.DB().QueryRow("SELECT revision FROM inbox_recipient_state WHERE project_id=? AND message_id=? AND worker_id=?", f.a, id, f.recipient).Scan(&storedRevision); err != nil || storedRevision != revision {
			t.Fatalf("native receipt revision got %d want %d: %v", storedRevision, revision, err)
		}
	}
	checkDelivery(false, false, 1)
	errorCode(t, f.request(http.MethodPost, f.path(f.a, "messages/"+id+"/ack"), f.clientA, f.sender, "wrong-recipient-ack", struct{}{}), http.StatusForbidden, "forbidden")
	ack := f.transition(f.a, f.clientA, f.recipient, id, "ack", "original-recipient-ack")
	if ack.ID != id || ack.Outcome != "acknowledged" {
		t.Fatal(ack)
	}
	checkDelivery(true, true, 2)
	w := f.request(http.MethodGet, f.path(f.a, "roles/coordinator/history?limit=1"), f.clientA, f.sender, "", nil)
	var history struct {
		Items []struct {
			Revision int64  `json:"revision"`
			WorkerID string `json:"worker_id"`
		} `json:"items"`
		Cursor  string `json:"cursor"`
		HasMore bool   `json:"has_more"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &history) != nil || len(history.Items) != 1 || history.Items[0].Revision != 2 || !history.HasMore {
		t.Fatal("history", w.Code, w.Body.String())
	}
	// Vacate, then a role in another project stays isolated.
	if got := set("helper", f.recipient, 0, "helper-1", http.StatusOK); got["revision"] != float64(1) {
		t.Fatal(got)
	}
	if got := set("helper", "", 1, "helper-vacate", http.StatusOK); got["state"] != "vacant" {
		t.Fatal("vacate", got)
	}
	send("role:helper", "to-vacant", http.StatusConflict)
	set("coordinator", f.bRecipient, 2, "cross-project", http.StatusNotFound)

	// A job address reaches its current assignee.
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at) VALUES(?,'job_roles','T','',?,'active',1,'2026-12-05T00:00:00Z','2026-12-05T00:00:00Z'),(?,'job_free','T','',NULL,'active',1,'2026-12-05T00:00:00Z','2026-12-05T00:00:00Z')`, f.a, f.recipient, f.a); err != nil {
		t.Fatal(err)
	}
	if got := send("job:job_roles", "to-job", http.StatusCreated); got["recipient_worker_id"] != f.recipient {
		t.Fatal("job address did not reach the assignee", got)
	}
	// A paused worker still receives, and every address says it is paused.
	set("helper", f.recipient, 2, "helper-paused", http.StatusOK)
	if _, err := f.store.DB().Exec(`INSERT INTO worker_pause_state(project_id,worker_id,revision,paused,reason) VALUES(?,?,1,1,'away')`, f.a, f.recipient); err != nil {
		t.Fatal(err)
	}
	f.askNotice = true
	for i, to := range []string{f.recipient, "role:helper", "job:job_roles"} {
		got := send(to, fmt.Sprintf("to-paused-%d", i), http.StatusCreated)
		notice, _ := got["worker_notice"].(map[string]any)
		if got["outcome"] != "sent" || notice["state"] != "paused" || notice["worker_id"] != f.recipient || notice["reason"] != "away" || notice["message"] == "" {
			t.Fatal("sender was not told about the paused worker", to, got)
		}
	}
	// An older client refuses unknown fields, so it gets the plain receipt,
	// also when it replays a send whose stored receipt has the notice.
	f.askNotice = false
	for key, to := range map[string]string{"to-paused-old": f.recipient, "to-paused-1": "role:helper"} {
		if got := send(to, key, http.StatusCreated); got["outcome"] != "sent" || got["worker_notice"] != nil {
			t.Fatal("a client that did not ask got the notice", key, got)
		}
	}
	set("helper", "", 3, "helper-vacate-2", http.StatusOK)
	send("job:job_free", "to-unassigned", http.StatusConflict)
	send("job:job_missing", "to-missing", http.StatusNotFound)

	// Retiring a holder leaves its role visibly vacant and tells the coordinator.
	set("review-queue-owner", f.recipient, 0, "rqo-1", http.StatusOK)
	if _, err := f.store.DB().Exec(`UPDATE inbox_recipient_state SET seen=1,acknowledged=1 WHERE worker_id=?`, f.recipient); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`DELETE FROM jobs WHERE worker_id=?`, f.recipient); err != nil {
		t.Fatal(err)
	}
	if r := f.request(http.MethodPost, f.path(f.a, "workers/"+f.recipient+"/retire"), f.clientA, f.sender, "retire", map[string]any{}); r.Code != http.StatusOK {
		t.Fatal("retire", r.Code, r.Body.String())
	}
	w = f.request(http.MethodGet, f.path(f.a, "roles"), f.clientA, f.sender, "", nil)
	var list struct {
		Items []struct {
			Role, State string
		} `json:"items"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	states := map[string]string{}
	for _, item := range list.Items {
		states[item.Role] = item.State
	}
	if states["review-queue-owner"] != "vacant_holder_retired" || states["coordinator"] != "held" || states["helper"] != "vacant" {
		t.Fatal("role states", states)
	}
	var notices int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE recipient_worker_id=? AND origin_kind='controller' AND body LIKE '%review-queue-owner%'`, f.sender).Scan(&notices); err != nil || notices != 1 {
		t.Fatal("coordinator not told about the vacant role", notices, err)
	}

	// When the coordinator itself retires nobody in the project can be told, so
	// the operators are. The last active operator cannot retire.
	if _, err := f.store.DB().Exec(`INSERT INTO instance_health_settings(id,operations_home_project_id,actor_id,updated_at) VALUES(1,?,'test','2026-12-22T00:00:00Z')`, f.b); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO instance_operators(project_id,worker_id) VALUES(?,?)`, f.b, f.bRecipient); err != nil {
		t.Fatal(err)
	}
	other := f.create(f.path(f.a, "workers"), map[string]any{"worker_type": "permanent", "name": "Closer"}, "")
	if r := f.request(http.MethodPost, f.path(f.a, "workers/"+f.sender+"/retire"), f.clientA, other, "retire-coordinator", map[string]any{}); r.Code != http.StatusOK {
		t.Fatal("retire coordinator", r.Code, r.Body.String())
	}
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=? AND origin_kind='controller' AND body LIKE '%no coordinator%vacant: coordinator%'`, f.b, f.bRecipient).Scan(&notices); err != nil || notices != 1 {
		t.Fatal("operations not told about a project without a coordinator", notices, err)
	}
	retireOperator := func(key string) *httptest.ResponseRecorder {
		return f.request(http.MethodPost, f.path(f.b, "workers/"+f.bRecipient+"/retire"), f.clientB, f.bSender, key, map[string]any{})
	}
	if r := retireOperator("last-operator"); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "last_operator") {
		t.Fatal("the last operator retired", r.Code, r.Body.String())
	}
	if _, err := f.store.DB().Exec(`INSERT INTO instance_operators(project_id,worker_id) VALUES(?,?)`, f.b, f.bSender); err != nil {
		t.Fatal(err)
	}
	if r := retireOperator("second-operator"); r.Code != http.StatusOK {
		t.Fatal("an operator with a colleague could not retire", r.Code, r.Body.String())
	}
}

// The 64-role limit counts names, vacant ones included, so the refusal must
// not suggest vacating; reusing an existing name still works.
func TestRoleLimitCountsVacantNames(t *testing.T) {
	f := setup(t)
	set := func(role, worker string, revision int64, key string, want int) string {
		t.Helper()
		w := f.request(http.MethodPut, f.path(f.a, "roles/"+role), f.clientA, f.sender, key, map[string]any{"expected_revision": revision, "worker_id": worker})
		if w.Code != want {
			t.Fatal(role, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	for i := range 64 {
		name := fmt.Sprintf("slot-%02d", i)
		set(name, f.recipient, 0, "create-"+name, http.StatusOK)
	}
	set("slot-00", "", 1, "vacate", http.StatusOK)
	body := set("extra-role", f.recipient, 0, "new-name", http.StatusConflict)
	if !strings.Contains(body, "role_limit") || !strings.Contains(body, "reuse an existing role name") || !strings.Contains(body, "Vacating a role does not free its name") {
		t.Fatal(body)
	}
	set("slot-00", f.sender, 2, "reuse", http.StatusOK)
}
