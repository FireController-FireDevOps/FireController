package client_test

import (
	"net/http/httptest"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestSelectedMessageReadsKeepReceiptsAndCursorScope(t *testing.T) {
	f := newMutationFixture(t)
	s := httptest.NewServer(f.handler)
	defer s.Close()
	sender := f.newClient(t, f.admin, f.sender, s.URL)
	recipient := f.newClient(t, f.admin, f.recipient, s.URL)
	ctx := t.Context()
	send := func(key, body string) client.MessageReceipt {
		t.Helper()
		v, err := sender.SendMessage(ctx, key, client.SendMessageRequest{RecipientWorkerID: f.recipient, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	first := send("selected-one", "old")
	second := send("selected-two", "new")
	if _, err := recipient.Acknowledge(ctx, "selected-ack", second.ID); err != nil {
		t.Fatal(err)
	}
	filter := client.InboxFilter{Newest: true}
	page, err := sender.Outbox(ctx, client.PageOptions{Limit: 1}, filter)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != second.ID || !page.Items[0].Acknowledged || !page.HasMore {
		t.Fatalf("newest should include handled: %+v %v", page, err)
	}
	next, err := sender.Outbox(ctx, client.PageOptions{Limit: 1, Cursor: page.Cursor}, filter)
	if err != nil || len(next.Items) != 1 || next.Items[0].ID != first.ID || next.HasMore {
		t.Fatalf("continuation: %+v %v", next, err)
	}
	if _, err := sender.Outbox(ctx, client.PageOptions{Cursor: page.Cursor}, client.InboxFilter{}); err == nil {
		t.Fatal("cross-order cursor accepted")
	}
	if _, err := sender.Inbox(ctx, client.PageOptions{Cursor: page.Cursor}, filter); err == nil {
		t.Fatal("cross-direction cursor accepted")
	}
	pending, err := sender.Outbox(ctx, client.PageOptions{}, client.InboxFilter{Newest: true, Unacknowledged: true})
	if err != nil || len(pending.Items) != 1 || pending.Items[0].ID != first.ID {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	snapshot, err := recipient.InboxSnapshot(ctx, client.PageOptions{Limit: 1}, filter)
	if err != nil || len(snapshot.Inbox.Items) != 1 || snapshot.Inbox.Items[0].ID != second.ID || snapshot.EventCursor == "" {
		t.Fatalf("newest snapshot: %+v %v", snapshot, err)
	}
	before, err := recipient.MessageDelivery(ctx, first.ID)
	if err != nil || before.Seen || before.Acknowledged {
		t.Fatalf("before: %+v %v", before, err)
	}
	msg, err := recipient.Message(ctx, first.ID)
	if err != nil || msg.ID != first.ID || msg.Body != "old" || msg.SenderWorkerID != f.sender || msg.RecipientWorkerID != f.recipient {
		t.Fatalf("message: %+v %v", msg, err)
	}
	after, err := recipient.MessageDelivery(ctx, first.ID)
	if err != nil || after != before {
		t.Fatalf("read changed receipt: %+v -> %+v %v", before, after, err)
	}
	if _, err := sender.Outbox(ctx, client.PageOptions{}, client.InboxFilter{Attention: true}); err == nil {
		t.Fatal("attention allowed in outbox")
	}
}
