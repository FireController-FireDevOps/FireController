package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/fixturestore/retiredcoordimport"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/coordimportmodel"
)

func TestImportedSenderAttributionSurvivesAllOrdinaryReads(t *testing.T) {
	f := newMutationFixture(t, coordimport.EnsureSchema)
	retiredcoordimport.Register(f.handler.(*http.ServeMux), f.store)
	srv := httptest.NewServer(f.handler)
	defer srv.Close()
	// Administrator acts as the recipient, not the attributed sender.
	receiver := f.newClient(t, f.admin, f.sender, srv.URL)
	sender := f.newClient(t, f.admin, f.recipient, srv.URL)
	batch := coordinationBatch()
	batch.RepositoryID = 1
	batch.Jobs = []coordimportmodel.PreparedJob{}
	batch.Messages = []coordimportmodel.PreparedMessage{{
		SourceKey: "historical", SenderWorkerID: f.recipient, RecipientWorkerID: f.sender,
		Body: "Selected historical attribution", CreatedAt: "2024-01-02T03:04:05Z",
	}}
	raw, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := receiver.PreviewCoordinationImport(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := receiver.ApplyCoordinationImport(t.Context(), "import-attribution", preview.PreviewSHA256, raw)
	if err != nil || len(receipt.MessageMappings) != 1 {
		t.Fatal(receipt, err)
	}
	historical := receipt.MessageMappings[0]
	// A genuine native send by the same worker in the same conversation
	// must keep normal wire shape and not inherit the historical marker.
	native, err := sender.SendMessage(t.Context(), "native-attribution", client.SendMessageRequest{
		RecipientWorkerID: f.sender, ReplyToMessageID: historical.MessageID, Body: "Authenticated reply",
	})
	if err != nil || native.ConversationID != historical.ConversationID {
		t.Fatal(native, err)
	}
	assertList := func(page client.Page[client.InboxItem], err error) {
		t.Helper()
		if err != nil || len(page.Items) != 2 {
			t.Fatalf("list: %+v %v", page, err)
		}
		for i, item := range page.Items {
			if item.SenderWorkerID != f.recipient || item.HistoricalImport != (i == 0) {
				t.Fatalf("incorrect attribution: %+v", item)
			}
		}
	}
	assertList(receiver.Inbox(t.Context(), client.PageOptions{}, client.InboxFilter{}))
	snapshot, err := receiver.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
	assertList(snapshot.Inbox, err)
	thread, err := receiver.Conversation(t.Context(), historical.ConversationID, client.PageOptions{})
	if err != nil || len(thread.Items) != 2 {
		t.Fatal(thread, err)
	}
	base := "/api/v1/projects/" + f.project
	outbox := f.call(t, "GET", base+"/outbox/"+f.recipient, f.admin, f.recipient, nil)
	items, ok := outbox["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatal(outbox)
	}
	for i, id := range []string{historical.MessageID, native.ID} {
		if thread.Items[i].ID != id || thread.Items[i].SenderWorkerID != f.recipient || thread.Items[i].HistoricalImport != (i == 0) {
			t.Fatal(thread.Items[i])
		}
		delivery, err := receiver.MessageDelivery(t.Context(), id)
		if err != nil || delivery.SenderWorkerID != f.recipient || delivery.HistoricalImport != (i == 0) {
			t.Fatal(delivery, err)
		}
		selected := f.call(t, "GET", base+"/messages/"+id, f.admin, f.sender, nil)
		rawDelivery := f.call(t, "GET", base+"/messages/"+id+"/delivery", f.admin, f.sender, nil)
		for _, item := range []map[string]any{selected, rawDelivery, items[i].(map[string]any)} {
			attribution, present := item["historical_import"]
			if item["id"] != id || item["sender_worker_id"] != f.recipient || present != (i == 0) || present && attribution != true {
				t.Fatalf("historical attribution or native wire compatibility lost: %+v", item)
			}
		}
	}
}
