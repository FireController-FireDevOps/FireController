package server_test

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestWorkerRetirementForwardsPendingMessagesAndWakesRetirer(t *testing.T) {
	f, project, actor, target := retirementFixture(t)
	base := "/api/v1/projects/" + project
	writer := "retire-with-project-write"
	f.grant(t, project, writer, true)
	sender := f.worker(t, project, "Original sender")
	live := httptest.NewServer(f.handler)
	defer live.Close()
	credential := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(credential, []byte(writer), 0600); err != nil {
		t.Fatal(err)
	}
	retirer, err := client.New(t.Context(), profile.Binding{Context: profile.Context{
		Profile: "fixture", ServerURL: live.URL, InstanceID: f.store.InstanceID(), ProjectID: project, WorkerID: actor,
	}, CredentialFile: credential})
	if err != nil {
		t.Fatal(err)
	}
	defer retirer.Close()

	send := func(body, reply, kind string) client.Message {
		t.Helper()
		input := map[string]any{"recipient_worker_id": target, "body": body, "kind": kind}
		if reply != "" {
			input["reply_to_message_id"] = reply
		}
		id := retirementJSON(t, f, "POST", base+"/messages", writer, sender, input, 201)["id"].(string)
		message, err := retirer.Message(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return message
	}
	acked := send("Acknowledged history", "", "report")
	unread := send("Unread message", acked.ID, "report")
	seen := send("Read but unanswered", unread.ID, "question")
	readReport := send("Read report", seen.ID, "report")
	retirementJSON(t, f, "POST", base+"/messages/"+seen.ID+"/seen", writer, target, map[string]any{}, 200)
	retirementJSON(t, f, "POST", base+"/messages/"+readReport.ID+"/seen", writer, target, map[string]any{}, 200)
	retirementJSON(t, f, "POST", base+"/messages/"+acked.ID+"/ack", writer, target, map[string]any{}, 200)

	snapshot, err := retirer.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := retirer.RetireWorker(t.Context(), "retire-with-messages", target)
	if err != nil || receipt.Outcome != "retired" {
		t.Fatal(receipt, err)
	}
	events, err := retirer.MessageEvents(t.Context(), snapshot.EventCursor, 20, 0)
	if err != nil || len(events.Items) != 2 {
		t.Fatal("normal incoming delivery events missing", events, err)
	}
	delivered := map[string]client.MessageEvent{}
	for _, event := range events.Items {
		delivered[event.ResourceID] = event
	}
	page, err := retirer.Inbox(t.Context(), client.PageOptions{}, client.InboxFilter{Unread: true, Unacknowledged: true})
	if err != nil || len(page.Items) != 2 {
		t.Fatal("both pending messages should arrive unread", page, err)
	}
	for _, original := range []client.Message{unread, seen} {
		value, err := retirer.Message(t.Context(), original.ID)
		if err != nil {
			t.Fatal(err)
		}
		forwarding := value.Forwarded
		if forwarding == nil || forwarding.FromWorkerID != target || forwarding.ActorWorkerID != actor || forwarding.ActorID != delivered[original.ID].ActorID {
			t.Fatal("retirement provenance lost", value, forwarding)
		}
		original.RecipientWorkerID = actor
		value.Forwarded = nil
		if value != original {
			t.Fatal("forwarding changed the original message", value, original)
		}
		event := delivered[original.ID]
		if event.Type != "message.sent" || event.Payload.RecipientWorkerID != actor || event.Payload.ConversationID != original.ConversationID ||
			event.Payload.SenderWorkerID == nil || *event.Payload.SenderWorkerID != sender {
			t.Fatal("unexpected delivery event", event)
		}
	}
	old, err := retirer.Inbox(t.Context(), client.PageOptions{}, client.InboxFilter{}, target)
	if err != nil || len(old.Items) != 2 || old.Items[0].ID != acked.ID || !old.Items[0].Acknowledged || old.Items[0].Forwarded != nil ||
		old.Items[1].ID != readReport.ID || !old.Items[1].Seen || old.Items[1].Forwarded != nil {
		t.Fatal("retired worker did not retain handled history", old, err)
	}
	if err := inbox.ValidateSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal("retirement forwarding invalidated snapshot", err)
	}
}
