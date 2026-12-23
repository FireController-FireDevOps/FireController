package coordimport_test

import (
	"encoding/json"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
)

// Ordinary reads mark administrator-supplied senders as historical, and a
// native reply in the same conversation keeps the plain wire shape.
func TestImportedSenderMarkedOnEveryOrdinaryRead(t *testing.T) {
	f := newImportFixture(t)
	recipient := f.workerFor(f.project, "Recipient")
	batch := messageBatch(f.worker, recipient, 0)
	receipt := checked[coordimport.Receipt](t, f.apply(batch, f.preview(batch), "marker"), 200)
	if len(receipt.MessageMappings) != 1 {
		t.Fatal("one message must be imported")
	}
	historical := receipt.MessageMappings[0]
	base := "/api/v1/projects/" + f.project
	native := checked[struct {
		ID             string `json:"id"`
		ConversationID string `json:"conversation_id"`
	}](t, f.call("POST", base+"/messages", f.admin, f.worker, "native-reply", map[string]string{
		"recipient_worker_id": recipient, "reply_to_message_id": historical.MessageID, "body": "Authenticated reply",
	}), 201)
	if native.ConversationID != historical.ConversationID {
		t.Fatal("native reply left the conversation")
	}
	marked := map[string]bool{historical.MessageID: true, native.ID: false}
	check := func(where string, items []map[string]json.RawMessage) {
		t.Helper()
		if len(items) != 2 {
			t.Fatalf("%s: want both messages, got %d", where, len(items))
		}
		for _, item := range items {
			var id string
			if err := json.Unmarshal(item["id"], &id); err != nil {
				t.Fatal(err)
			}
			value, present := item["historical_import"]
			if want, ok := marked[id]; !ok || present != want || present && string(value) != "true" {
				t.Fatalf("%s: wrong marker on %s: %s", where, id, value)
			}
		}
	}
	type page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	check("outbox", checked[page](t, f.call("GET", base+"/outbox/"+f.worker, f.admin, f.worker, "", nil), 200).Items)
	check("conversation", checked[page](t, f.call("GET", base+"/conversations/"+historical.ConversationID, f.admin, f.worker, "", nil), 200).Items)
	var selected, deliveries []map[string]json.RawMessage
	for _, id := range []string{historical.MessageID, native.ID} {
		selected = append(selected, checked[map[string]json.RawMessage](t, f.call("GET", base+"/messages/"+id, f.admin, f.worker, "", nil), 200))
		deliveries = append(deliveries, checked[map[string]json.RawMessage](t, f.call("GET", base+"/messages/"+id+"/delivery", f.admin, f.worker, "", nil), 200))
	}
	check("message", selected)
	check("delivery", deliveries)
	check("inbox", checked[page](t, f.call("GET", base+"/inbox/"+recipient, f.admin, recipient, "", nil), 200).Items)
}
