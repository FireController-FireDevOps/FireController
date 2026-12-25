package client_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestRetainedReplySenderReadersAgainstNativeRoutes(t *testing.T) {
	for _, sample := range []struct{ name, id string }{
		{"opaque", "retained%worker"},
		{"header-byte-boundary", strings.Repeat("é", 63) + "%x"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			f := newMutationFixture(t, inbox.EnsureRolesSchema)
			server := httptest.NewServer(f.handler)
			defer server.Close()
			c := f.newClient(t, f.admin, f.sender, server.URL)
			if _, err := f.store.DB().Exec("INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.project, sample.id, "Retained sender"); err != nil {
				t.Fatal(err)
			}
			base := "/api/v1/projects/" + f.project
			job := f.call(t, http.MethodPost, base+"/jobs", f.admin, f.sender, map[string]string{"title": "Actual retained assignment", "worker_id": sample.id})
			first, err := c.SendMessage(t.Context(), "original", client.SendMessageRequest{RecipientWorkerID: "job:" + job["id"].(string), Body: "Original"})
			if err != nil || first.RecipientWorkerID != sample.id {
				t.Fatal(first, err)
			}
			before, err := c.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
			if err != nil {
				t.Fatal(err)
			}
			// The retained worker is a valid authenticated server member, even
			// though strict client request selectors deliberately do not admit it.
			if client.ValidID(sample.id) {
				t.Fatal("fixture must fail request selector grammar")
			}
			reply := f.call(t, http.MethodPost, base+"/messages", f.admin, sample.id, map[string]string{"recipient_worker_id": f.sender, "body": "Retained reply", "reply_to_message_id": first.ID})
			id := reply["id"].(string)
			t.Run("inbox", func(t *testing.T) {
				page, err := c.Inbox(t.Context(), client.PageOptions{}, client.InboxFilter{})
				if err != nil || len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].SenderWorkerID != sample.id {
					t.Fatal(page, err)
				}
			})
			t.Run("conversation", func(t *testing.T) {
				page, err := c.Conversation(t.Context(), first.ConversationID, client.PageOptions{})
				if err != nil || len(page.Items) != 2 || page.Items[1].ID != id || page.Items[1].SenderWorkerID != sample.id {
					t.Fatal(page, err)
				}
			})
			t.Run("delivery", func(t *testing.T) {
				value, err := c.MessageDelivery(t.Context(), id)
				if err != nil || value.ID != id || value.SenderWorkerID != sample.id || value.RecipientWorkerID != f.sender {
					t.Fatal(value, err)
				}
			})
			t.Run("snapshot", func(t *testing.T) {
				value, err := c.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
				if err != nil || len(value.Inbox.Items) != 1 || value.Inbox.Items[0].SenderWorkerID != sample.id {
					t.Fatal(value, err)
				}
			})
			t.Run("events", func(t *testing.T) {
				page, err := c.MessageEvents(t.Context(), before.EventCursor, 10, 0)
				if err != nil || len(page.Items) != 1 || page.Items[0].ResourceID != id || page.Items[0].Payload.SenderWorkerID == nil || *page.Items[0].Payload.SenderWorkerID != sample.id {
					t.Fatal(page, err)
				}
			})
			_, err = c.MessageDelivery(t.Context(), sample.id)
			checkError(t, err, "validation_failed")
		})
	}
}

func TestStoredSenderReadersValidateIdentityBoundary(t *testing.T) {
	for _, sample := range []struct {
		sender string
		valid  bool
	}{
		{"", false}, {" worker", false}, {"worker ", false},
		{strings.Repeat("é", 128) + "x", false},
		{strings.Repeat("é", 128), true}, {"retained%worker", true},
	} {
		sender := sample.sender
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/instance" {
				handshake(w)
				return
			}
			const stamp = "2026-01-01T00:00:00Z"
			item := client.InboxItem{ID: "message-one", ConversationID: "conversation-one", SenderWorkerID: sender, RecipientWorkerID: "worker-one", Preview: "Body", CreatedAt: stamp}
			switch {
			case strings.HasSuffix(r.URL.Path, "/snapshot"):
				write(w, 200, client.InboxSnapshot{Inbox: client.Page[client.InboxItem]{Items: []client.InboxItem{item}}, EventCursor: "cursor"})
			case strings.Contains(r.URL.Path, "/inbox/"):
				write(w, 200, client.Page[client.InboxItem]{Items: []client.InboxItem{item}})
			case strings.Contains(r.URL.Path, "/conversations/"):
				write(w, 200, client.ConversationPage{ConversationID: "conversation-one", RootMessageID: "message-one", Items: []client.Message{{ID: "message-one", ConversationID: "conversation-one", SenderWorkerID: sender, RecipientWorkerID: "worker-one", Body: "Body", CreatedAt: stamp}}})
			case strings.HasSuffix(r.URL.Path, "/message-events"):
				write(w, 200, client.MessageEventPage{Items: []client.MessageEvent{{Sequence: 1, ProjectID: "project-one", Type: "message.sent", ResourceID: "message-one", Revision: 1, ActorID: "actor", CreatedAt: stamp, Payload: client.MessageEventPayload{ConversationID: "conversation-one", RecipientWorkerID: "worker-one", SenderWorkerID: &sender}}}, Cursor: "cursor"})
			default:
				write(w, 200, client.MessageDeliveryWorkflow{ID: "message-one", SenderWorkerID: sender, RecipientWorkerID: "worker-one", Kind: "report", ReceiptRevision: 1})
			}
		}))
		c := newClient(t, server)
		validate := func(err error) {
			t.Helper()
			if sample.valid {
				if err != nil {
					t.Fatal("valid stored sender rejected", err)
				}
			} else {
				checkError(t, err, "invalid_response")
			}
		}
		_, err := c.Inbox(t.Context(), client.PageOptions{}, client.InboxFilter{})
		validate(err)
		_, err = c.Conversation(t.Context(), "conversation-one", client.PageOptions{})
		validate(err)
		_, err = c.MessageDelivery(t.Context(), "message-one")
		validate(err)
		_, err = c.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
		validate(err)
		_, err = c.MessageEvents(t.Context(), "original-cursor", 10, 0)
		validate(err)
		server.Close()
	}
}
