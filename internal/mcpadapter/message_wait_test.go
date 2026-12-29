package mcpadapter_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMessageWaitToolsSDKDiscoveryQuietConcurrentDeliveryAndCancel(t *testing.T) {
	f := mutationFixture(t)
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	streamCtx, stopStreams := context.WithCancel(t.Context())
	server.RegisterMessageStream(mux, f.store, streamCtx)
	entered, released := make(chan struct{}, 4), make(chan struct{}, 4)
	var streams, writes atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/stream") {
			streams.Add(1)
			entered <- struct{}{}
			defer func() { released <- struct{}{} }()
		}
		mux.ServeHTTP(w, r)
	}))
	defer service.Close()
	defer stopStreams()
	identity := profile.Context{Profile: "chosen", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.recipient}
	session := reviewControlsStdio(t, profiles(t, map[string]profile.Context{"chosen": identity}, f.credential), "chosen")
	tools, err := allDiscoveredTools(t, session)
	if err != nil || len(tools.Tools) == 0 || tools.NextCursor != "" {
		t.Fatal("discovery", err)
	}
	reads, writesCount := 0, 0
	found := false
	for _, tool := range tools.Tools {
		if tool.Name != "wait_for_messages" {
			continue
		}
		found = true
		for _, contract := range []string{"No acknowledgments or provider work", "last validated cursor", "original call budget", "Subsequent waits are explicit calls", "Background delivery depends on host"} {
			if !strings.Contains(tool.Description, contract) {
				t.Fatalf("wait description omits %q: %s", contract, tool.Description)
			}
		}
		if strings.Contains(tool.Description, "No acknowledgments, provider work or auto-reconnect") {
			t.Fatal("wait description forbids supported within-call reconnect")
		}
		if tool.Annotations.ReadOnlyHint {
			reads++
		} else {
			writesCount++
		}

		var schema struct {
			Properties map[string]any
			Required   []string
			Additional bool `json:"additionalProperties"`
		}
		raw, _ := json.Marshal(tool.InputSchema)
		if json.Unmarshal(raw, &schema) != nil || len(schema.Properties) != 4 || schema.Properties["include_assignments"] == nil || len(schema.Required) != 1 || schema.Required[0] != "cursor" || schema.Additional || !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint || tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
			t.Fatal("schema/annotations")
		}
	}
	if !found || reads != 1 || writesCount != 0 {
		t.Fatal("census", found, reads, writesCount)
	}
	var snapshot client.InboxSnapshot
	decodeResult(t, call(t, session, "inbox_snapshot", nil), &snapshot)
	type outcome struct {
		value *mcp.CallToolResult
		err   error
	}
	start := func(ctx context.Context, args map[string]any) <-chan outcome {
		done := make(chan outcome, 1)
		go func() {
			v, e := session.CallTool(ctx, &mcp.CallToolParams{Name: "wait_for_messages", Arguments: args})
			done <- outcome{v, e}
		}()
		return done
	}
	done := start(t.Context(), map[string]any{"cursor": snapshot.EventCursor})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("stream not opened")
	}
	// The same official SDK stdio session remains available during a pending wait.
	concurrentCtx, cancelRead := context.WithTimeout(t.Context(), time.Second)
	concurrent, err := session.CallTool(concurrentCtx, &mcp.CallToolParams{Name: "workers_list", Arguments: map[string]any{"limit": 1}})
	cancelRead()
	if err != nil || concurrent.IsError {
		t.Fatal("concurrent read blocked", err)
	}
	select {
	case result := <-done:
		t.Fatal("empty readiness exposed", result.err)
	case <-time.After(80 * time.Millisecond):
	}
	message := apiRequest(t, f.handler, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, "quiet-message", f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"Private source body"}`, 201)
	var page client.MessageEventPage
	select {
	case result := <-done:
		if result.err != nil {
			t.Fatal(result.err)
		}
		decodeResult(t, result.value, &page)
		raw, _ := json.Marshal(result.value)
		if strings.Contains(string(raw), "Private source body") {
			t.Fatal("full body leaked")
		}
	case <-time.After(time.Second):
		t.Fatal("message not delivered")
	}
	if len(page.Items) != 1 || page.Items[0].ResourceID != message["id"] || page.Items[0].Type != "message.sent" || page.TimedOut {
		t.Fatal("message page", page)
	}
	<-released
	var before int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM events").Scan(&before); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done = start(ctx, map[string]any{"cursor": page.Cursor, "wait_seconds": 50, "limit": 100})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("second stream not opened")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SDK cancellation not returned")
	}
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("forwarded stream leaked")
	}
	// Cancellation is a read and leaves the session usable for an explicit next wait.
	var expired client.MessageEventPage
	decodeResult(t, call(t, session, "wait_for_messages", map[string]any{"cursor": page.Cursor, "wait_seconds": 1}), &expired)
	if !expired.TimedOut || expired.Items == nil || len(expired.Items) != 0 || expired.HasMore || expired.Cursor == "" {
		t.Fatal("timeout", expired)
	}
	<-entered
	<-released
	var after, seen, ack int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM events").Scan(&after); err != nil || after != before {
		t.Fatal("durable wait effect", err)
	}
	if err = f.store.DB().QueryRow("SELECT seen,acknowledged FROM inbox_recipient_state WHERE message_id=?", message["id"]).Scan(&seen, &ack); err != nil || seen != 0 || ack != 0 {
		t.Fatal("automatic acknowledgement", err)
	}
	if streams.Load() != 3 || writes.Load() != 0 || f.providers.Load() != 1 {
		t.Fatal("hidden retry/write/provider", streams.Load(), writes.Load(), f.providers.Load())
	}

	// New optional native mode uses the same actual session, without activating it
	// for legacy callers. Recovery preserves the old assignment position.
	var assignmentStart client.InboxSnapshot
	decodeResult(t, call(t, session, "inbox_snapshot", nil), &assignmentStart)
	job := apiRequest(t, f.handler, http.MethodPost, "/api/v1/projects/"+f.project+"/jobs", f.admin, "mcp-assignment", f.sender, `{"title":"PRIVATE JOB BRIEF","worker_id":"`+f.recipient+`"}`, 201)
	var selected client.MessageEventPage
	selectedResult := call(t, session, "wait_for_messages", map[string]any{"cursor": assignmentStart.EventCursor, "include_assignments": true, "wait_seconds": 2})
	if raw, err := json.Marshal(selectedResult); err != nil || strings.Contains(string(raw), "PRIVATE JOB BRIEF") {
		t.Fatal("assignment result could not be encoded or exposed the private title", err)
	}
	decodeResult(t, selectedResult, &selected)
	<-entered
	<-released
	if len(selected.Items) != 1 || selected.Items[0].Type != "job.assigned" || selected.Items[0].ResourceID != job["id"] || selected.Items[0].Payload.ConversationID != "" {
		t.Fatal(selected)
	}
	var defaultReplay client.MessageEventPage
	decodeResult(t, call(t, session, "inbox_events", map[string]any{"cursor": assignmentStart.EventCursor}), &defaultReplay)
	if len(defaultReplay.Items) != 0 {
		t.Fatal("default event selection changed", defaultReplay)
	}
	var recovery client.InboxSnapshot
	decodeResult(t, call(t, session, "inbox_snapshot", map[string]any{"assignment_after": assignmentStart.EventCursor}), &recovery)
	var recovered client.MessageEventPage
	recoveredResult := call(t, session, "inbox_events", map[string]any{"cursor": recovery.EventCursor, "include_assignments": true})
	if raw, err := json.Marshal(recoveredResult); err != nil || strings.Contains(string(raw), "PRIVATE JOB BRIEF") {
		t.Fatal("assignment result could not be encoded or exposed the private title", err)
	}
	decodeResult(t, recoveredResult, &recovered)
	if len(recovered.Items) != 1 || recovered.Items[0].Sequence != selected.Items[0].Sequence || writes.Load() != 0 {
		t.Fatal("recovery or read custody", recovered, writes.Load())
	}
}

func TestMessageWaitToolsInvalidBeforeCredentialsOrHTTP(t *testing.T) {
	var calls atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer service.Close()
	identity := localContext()
	identity.ServerURL = service.URL
	session := connect(t, adapter(t, profiles(t, map[string]profile.Context{"alpha": identity}, "missing-credential"), "alpha"), "")
	for _, bad := range []int{0, client.MessageWaitMaxSeconds + 1} {
		d := diagnosticResult(t, call(t, session, "wait_for_messages", map[string]any{"cursor": "PRIVATE", "wait_seconds": bad}), "invalid_arguments", false)
		if !strings.Contains(d.Message, "wait_seconds") || !strings.Contains(d.Message, "1 through 60") || strings.Contains(d.Message, "PRIVATE") {
			t.Fatal(d)
		}
	}
	for _, raw := range []string{`{}`, `null`, `{"cursor":null}`, `{"cursor":""}`, `{"cursor":" x"}`, `{"cursor":"x\n"}`, `{"cursor":"\ud800"}`, `{"cursor":"x","cursor":"y"}`, `{"Cursor":"x"}`, `{"cursor":"` + strings.Repeat("é", 2048) + `x"}`, `{"cursor":"x","limit":0}`, `{"cursor":"x","limit":101}`, `{"cursor":"x","limit":null}`, `{"cursor":"x","limit":1.0}`, `{"cursor":"x","wait_seconds":0}`, `{"cursor":"x","wait_seconds":61}`, `{"cursor":"x","wait_seconds":null}`, `{"cursor":"x","wait_seconds":"1"}`, `{"cursor":"x","wait_seconds":1e0}`, `{"cursor":"x","wait_seconds":1,"wait_seconds":2}`, `{"cursor":"x","worker_id":"other"}`, `{"cursor":"x","unread":true}`} {
		diagnosticResult(t, call(t, session, "wait_for_messages", json.RawMessage(raw)), "invalid_arguments", false)
	}
	if calls.Load() != 0 {
		t.Fatal("invalid input contacted service")
	}
}
