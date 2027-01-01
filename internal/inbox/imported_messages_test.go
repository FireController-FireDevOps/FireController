package inbox_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// The coordination import was removed, but the messages it stored stay marked
// on every read, and retention never deletes their conversation. A native
// reply in the same conversation keeps the plain wire shape.
func TestImportedMessagesStayMarkedAndKept(t *testing.T) {
	f := setup(t)
	if err := f.store.EnsureSchema(t.Context(), "coordination_import"); err != nil {
		t.Fatal(err)
	}
	imported := f.send(f.a, f.clientA, f.sender, f.recipient, "imported", "", "")
	reply := f.send(f.a, f.clientA, f.recipient, f.sender, "native reply", imported.ID, "")
	for _, insert := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO coordination_import_batches(project_id,revision,source,source_sha256,payload_sha256,actor_id,worker_id,created_at) VALUES(?,1,'export','hash','hash','actor',?,'2026-10-20T00:00:00Z')`, []any{f.a, f.sender}},
		{`INSERT INTO coordination_import_messages(project_id,source,source_key,message_id,conversation_id,reply_message_id,import_revision,item_sha256,source_sha256,item_json,created_at) VALUES(?,'export','one',?,?,'',1,'hash','hash','{}','2026-10-20T00:00:00Z')`, []any{f.a, imported.ID, imported.ConversationID}},
	} {
		if _, err := f.store.DB().Exec(insert.query, insert.args...); err != nil {
			t.Fatal(err)
		}
	}
	marked := map[string]bool{imported.ID: true, reply.ID: false}
	check := func(where string, want int, items ...map[string]json.RawMessage) {
		t.Helper()
		if len(items) != want {
			t.Fatalf("%s: want %d messages, got %d", where, want, len(items))
		}
		seen := map[string]bool{}
		for _, item := range items {
			var id string
			if err := json.Unmarshal(item["id"], &id); err != nil {
				t.Fatal(err)
			}
			if seen[id] {
				t.Fatalf("%s: message %s is listed twice", where, id)
			}
			seen[id] = true
			value, present := item["historical_import"]
			if mark, known := marked[id]; !known || present != mark || present && string(value) != "true" {
				t.Fatalf("%s: wrong mark on %s: %s", where, id, value)
			}
		}
	}
	page := func(path, worker string) []map[string]json.RawMessage {
		t.Helper()
		var got struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		decode(t, f.request("GET", f.path(f.a, path), f.clientA, worker, "", nil), http.StatusOK, &got)
		return got.Items
	}
	one := func(path string) map[string]json.RawMessage {
		t.Helper()
		var got map[string]json.RawMessage
		decode(t, f.request("GET", f.path(f.a, path), f.clientA, f.sender, "", nil), http.StatusOK, &got)
		return got
	}
	check("inbox", 1, page("inbox/"+f.recipient, f.recipient)...)
	check("outbox", 1, page("outbox/"+f.sender, f.sender)...)
	check("conversation", 2, page("conversations/"+imported.ConversationID, f.sender)...)
	for id := range marked {
		message, delivery := one("messages/"+id), one("messages/"+id+"/delivery")
		check("message", 1, message)
		check("delivery", 1, delivery)
		if want := strconv.Quote(id); string(message["id"]) != want || string(delivery["id"]) != want {
			t.Fatalf("asked for %s, got message %s and delivery %s", want, message["id"], delivery["id"])
		}
	}
	f.transition(f.a, f.clientA, f.recipient, imported.ID, "ack", "")
	f.transition(f.a, f.clientA, f.sender, reply.ID, "ack", "")
	if n, err := inbox.PruneAcknowledgedConversations(t.Context(), f.store, time.Now().Add(time.Hour), false); err != nil || n["inbox_conversations"] != 0 {
		t.Fatal("imported conversation pruned", n, err)
	}
}
