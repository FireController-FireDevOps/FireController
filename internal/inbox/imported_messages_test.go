package inbox_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
)

// The coordination import was removed, but the messages it stored stay marked
// on every read. A native
// reply in the same conversation keeps the plain wire shape.
func TestImportedMessagesStayMarked(t *testing.T) {
	f := setup(t)
	if err := coordimport.EnsureSchema(t.Context(), f.store); err != nil {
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
		// The import wrote no send event, which is what marks its messages.
		{`DELETE FROM events WHERE project_id=? AND resource_id=? AND event_type='message.sent'`, []any{f.a, imported.ID}},
		{`UPDATE inbox_worker_creation SET sent_sequence=0 WHERE message_sequence=(SELECT sequence FROM inbox_messages WHERE project_id=? AND id=?)`, []any{f.a, imported.ID}},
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
	for path, worker := range map[string]string{"inbox/" + f.recipient: f.recipient, "outbox/" + f.sender: f.sender} {
		items := page(path, worker)
		check(path, 1, items...)
		if want := strconv.Quote(imported.ID); string(items[0]["id"]) != want {
			t.Fatalf("%s: want the imported message %s, got %s", path, want, items[0]["id"])
		}
	}
	check("conversation", 2, page("conversations/"+imported.ConversationID, f.sender)...)
	for id := range marked {
		message, delivery := one("messages/"+id), one("messages/"+id+"/delivery")
		check("message", 1, message)
		check("delivery", 1, delivery)
		if want := strconv.Quote(id); string(message["id"]) != want || string(delivery["id"]) != want {
			t.Fatalf("asked for %s, got message %s and delivery %s", want, message["id"], delivery["id"])
		}
	}
}
