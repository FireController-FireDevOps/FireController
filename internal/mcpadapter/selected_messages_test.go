package mcpadapter_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestSelectedMessagesCLIAndSDKReadOnly(t *testing.T) {
	f := mutationFixture(t)
	base := "/api/v1/projects/" + f.project
	first := apiRequest(t, f.handler, "POST", base+"/messages", f.admin, "newest-old", f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"old"}`, 201)["id"].(string)
	latest := apiRequest(t, f.handler, "POST", base+"/messages", f.admin, "newest-new", f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"new"}`, 201)["id"].(string)
	apiRequest(t, f.handler, "POST", base+"/messages/"+latest+"/ack", f.admin, "newest-ack", f.recipient, "{}", 200)
	var reads, writes atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.Add(1)
		}
		if strings.HasPrefix(r.URL.Path, base+"/") {
			reads.Add(1)
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer service.Close()
	path := profiles(t, map[string]profile.Context{
		"sender":    {Profile: "sender", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender},
		"recipient": {Profile: "recipient", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.recipient},
	}, f.credential)
	sender := reviewControlsStdio(t, path, "sender")
	recipient := reviewControlsStdio(t, path, "recipient")
	var page client.Page[client.InboxItem]
	decodeResult(t, call(t, sender, "outbox_list", map[string]any{"newest": true, "limit": 1}), &page)
	if len(page.Items) != 1 || page.Items[0].ID != latest || !page.Items[0].Acknowledged || !page.HasMore {
		t.Fatal(page)
	}
	var next client.Page[client.InboxItem]
	decodeResult(t, call(t, sender, "outbox_list", map[string]any{"newest": true, "limit": 1, "cursor": page.Cursor}), &next)
	if len(next.Items) != 1 || next.Items[0].ID != first || next.Items[0].Acknowledged || next.HasMore || next.Cursor != "" {
		t.Fatal(next)
	}
	var snapshot client.InboxSnapshot
	decodeResult(t, call(t, recipient, "inbox_snapshot", map[string]any{"newest": true, "limit": 1}), &snapshot)
	if len(snapshot.Inbox.Items) != 1 || snapshot.Inbox.Items[0].ID != latest || snapshot.EventCursor == "" {
		t.Fatal(snapshot)
	}
	var before, after client.MessageDeliveryWorkflow
	decodeResult(t, call(t, recipient, "inbox_delivery_read", map[string]any{"message_id": first}), &before)
	var message client.Message
	decodeResult(t, call(t, recipient, "inbox_message_read", map[string]any{"message_id": first}), &message)
	decodeResult(t, call(t, recipient, "inbox_delivery_read", map[string]any{"message_id": first}), &after)
	if message.Body != "old" || after != before || after.Seen || after.Acknowledged {
		t.Fatal(message, before, after)
	}
	start := reads.Load()
	var out, diagnostic bytes.Buffer
	var cliMessage client.Message
	if code := cli.Run([]string{"--profiles-file", path, "--profile", "recipient", "inbox", "read", first}, nil, &out, &diagnostic); code != cli.ExitSuccess || diagnostic.Len() != 0 || json.Unmarshal(out.Bytes(), &cliMessage) != nil || cliMessage.ID != first || cliMessage.Body != "old" || reads.Load() != start+1 {
		t.Fatal(code, out.String(), diagnostic.String(), reads.Load()-start)
	}
	out.Reset()
	var cliPage client.Page[client.InboxItem]
	if code := cli.Run([]string{"--profiles-file", path, "--profile", "sender", "inbox", "outbox", "--newest", "--unacknowledged"}, nil, &out, &diagnostic); code != cli.ExitSuccess || diagnostic.Len() != 0 || json.Unmarshal(out.Bytes(), &cliPage) != nil || len(cliPage.Items) != 1 || cliPage.Items[0].ID != first || cliPage.Items[0].Acknowledged {
		t.Fatal(code, out.String(), diagnostic.String())
	}
	start = reads.Load()
	for _, raw := range []json.RawMessage{json.RawMessage(`{"worker_id":"other"}`), json.RawMessage(`{"newest":"true"}`), json.RawMessage(`{"newest":null}`)} {
		errorResult(t, call(t, sender, "outbox_list", raw), "invalid_arguments")
	}
	if writes.Load() != 0 || reads.Load() != start {
		t.Fatal("read mutated or invalid input contacted service", writes.Load(), reads.Load()-start)
	}
}
