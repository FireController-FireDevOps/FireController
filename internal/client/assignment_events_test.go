package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

type assignmentReadyWriter struct {
	http.ResponseWriter
	once  sync.Once
	ready chan struct{}
}

func (w *assignmentReadyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *assignmentReadyWriter) Flush() {
	w.ResponseWriter.(http.Flusher).Flush()
	w.once.Do(func() { w.ready <- struct{}{} })
}

func TestAssignmentEventsActualQuietWaitFiniteReplayReassignmentAndCancellation(t *testing.T) {
	f := newMutationFixture(t)
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	server.RegisterMessageStream(mux, f.store, t.Context())
	ready := make(chan struct{}, 4)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/message-events/stream") {
			if r.URL.Query().Get("include_assignments") != "true" {
				t.Error("typed wait did not select assignments")
			}
			mux.ServeHTTP(&assignmentReadyWriter{ResponseWriter: w, ready: ready}, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	receiver, sender := f.newClient(t, f.admin, f.recipient, s.URL), f.newClient(t, f.admin, f.sender, s.URL)
	snapshot, err := receiver.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		page client.MessageEventPage
		err  error
	}
	finished := make(chan result, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	go func() {
		p, e := receiver.WaitForMessagesWithAssignments(ctx, snapshot.EventCursor, 20, 3)
		finished <- result{p, e}
	}()
	select {
	case <-ready:
	case result := <-finished:
		t.Fatal("quiet wait ended before it established readiness", result)
	case <-ctx.Done():
		t.Fatal("quiet wait never established")
	}
	// Self assignment and unrelated ownership must not complete this wait.
	if _, err := sender.CreateJob(t.Context(), "self-create", client.CreateJobRequest{Title: "Own work", WorkerID: f.sender}); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-finished:
		t.Fatal("irrelevant or self assignment completed another worker's wait", result)
	case <-time.After(30 * time.Millisecond):
	}
	created, err := sender.CreateJob(t.Context(), "incoming-create", client.CreateJobRequest{Title: "PRIVATE_TITLE", Brief: "PRIVATE_BRIEF", WorkerID: f.recipient})
	if err != nil {
		t.Fatal(err)
	}
	var delivered client.MessageEventPage
	select {
	case result := <-finished:
		if result.err != nil || len(result.page.Items) != 1 || result.page.Items[0].Type != "job.assigned" || result.page.Items[0].ResourceID != created.ID || result.page.TimedOut {
			t.Fatal("assignment did not complete the original quiet wait", result)
		}
		delivered = result.page
	case <-ctx.Done():
		t.Fatal("committed assignment did not wake the active quiet wait")
	}
	replay, err := receiver.MessageEventsWithAssignments(t.Context(), snapshot.EventCursor, 20, 0)
	if err != nil || len(replay.Items) != 1 || replay.Items[0].Sequence != delivered.Items[0].Sequence {
		t.Fatal("finite replay did not retain quiet assignment delivery", replay, err)
	}
	ordinary, err := receiver.MessageEvents(t.Context(), snapshot.EventCursor, 20, 0)
	if err != nil || len(ordinary.Items) != 0 {
		t.Fatal("message-only typed replay changed", ordinary, err)
	}
	legacy := f.call(t, "GET", "/api/v1/projects/"+f.project+"/message-events?cursor="+url.QueryEscape(snapshot.EventCursor), f.admin, f.recipient, nil)
	if len(legacy["items"].([]any)) != 0 {
		t.Fatal("old HTTP request unexpectedly received assignment events", legacy)
	}
	advanced, err := receiver.MessageEventsWithAssignments(t.Context(), legacy["cursor"].(string), 20, 0)
	if err != nil || len(advanced.Items) != 0 {
		t.Fatal("new selection retrospectively replayed a filtered suffix", advanced, err)
	}
	senderSnapshot, err := sender.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	f.call(t, "PATCH", "/api/v1/projects/"+f.project+"/jobs/"+created.ID, f.admin, "", map[string]any{"expected_revision": 1, "worker_id": f.sender})
	for _, target := range []struct {
		c      *client.Client
		cursor string
		kind   string
	}{{receiver, delivered.Cursor, "job.unassigned"}, {sender, senderSnapshot.EventCursor, "job.assigned"}} {
		page, err := target.c.MessageEventsWithAssignments(t.Context(), target.cursor, 20, 0)
		if err != nil || len(page.Items) != 1 || page.Items[0].Type != target.kind || page.Items[0].Revision != 2 || page.Items[0].Payload.SenderWorkerID != nil || page.Items[0].Payload.ConversationID != "" {
			t.Fatal("administrative transfer lost affected-worker attention", page, err)
		}
	}
	before, providerCalls := f.eventCount(t), f.providerCalls.Load()
	ctxCancel, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	go func() {
		p, e := receiver.WaitForMessagesWithAssignments(ctxCancel, advanced.Cursor, 20, 3)
		finished <- result{p, e}
	}()
	// This cursor precedes unassignment, so consume that attention first.
	var first result
	select {
	case first = <-finished:
	case <-ctxCancel.Done():
		t.Fatal("assignment readiness backlog did not return")
	}
	if first.err != nil || len(first.page.Items) != 1 || first.page.Items[0].Type != "job.unassigned" {
		t.Fatal("assignment readiness page did not return relevant backlog", first)
	}
	select {
	case <-ready:
	case <-ctxCancel.Done():
		t.Fatal("assignment backlog never established readiness")
	}
	go func() {
		p, e := receiver.WaitForMessagesWithAssignments(ctxCancel, first.page.Cursor, 20, 3)
		finished <- result{p, e}
	}()
	select {
	case <-ready:
	case result := <-finished:
		t.Fatal("assignment wait ended before cancellation readiness", result)
	case <-ctxCancel.Done():
		t.Fatal("assignment cancellation wait never established readiness")
	}
	stop()
	select {
	case result := <-finished:
		checkError(t, result.err, "canceled")
	case <-time.After(time.Second):
		t.Fatal("cancelled assignment wait retained its connection")
	}
	if f.eventCount(t) != before || f.providerCalls.Load() != providerCalls {
		t.Fatal("attention reads or cancellation changed state or called a provider")
	}
	inbox, err := receiver.Inbox(t.Context(), client.PageOptions{}, client.InboxFilter{})
	if err != nil || len(inbox.Items) != 0 {
		t.Fatal("assignments manufactured durable messages", inbox, err)
	}
}

func TestAssignmentEventClientStrictPerKindPayloads(t *testing.T) {
	valid := `{"items":[{"sequence":7,"project_id":"project-one","type":"job.assigned","resource_id":"job-one","revision":2,"actor_id":"principal-one","payload":{"recipient_worker_id":"worker-one"},"created_at":"2026-10-15T12:30:00Z"}],"cursor":"next","has_more":false,"timed_out":false}`
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"admin", valid, true},
		{"worker", strings.Replace(valid, `"recipient_worker_id":"worker-one"`, `"recipient_worker_id":"worker-one","sender_worker_id":"other-worker"`, 1), true},
		{"unassigned", strings.Replace(valid, "job.assigned", "job.unassigned", 1), true},
		{"ready", strings.Replace(valid, "job.assigned", "job.ready", 1), false},
		{"other project", strings.Replace(valid, "project-one", "other-project", 1), false},
		{"other recipient", strings.Replace(valid, "worker-one", "other-worker", 1), false},
		{"wrong origin", strings.Replace(valid, `"recipient_worker_id":"worker-one"`, `"recipient_worker_id":"worker-one","origin_kind":"controller"`, 1), false},
		{"conversation", strings.Replace(valid, `"recipient_worker_id":"worker-one"`, `"recipient_worker_id":"worker-one","conversation_id":"conversation-one"`, 1), false},
		{"self", strings.Replace(valid, `"recipient_worker_id":"worker-one"`, `"recipient_worker_id":"worker-one","sender_worker_id":"worker-one"`, 1), false},
		{"bad_sender", strings.Replace(valid, `"recipient_worker_id":"worker-one"`, `"recipient_worker_id":"worker-one","sender_worker_id":""`, 1), false},
		{"message_without_conversation", strings.Replace(valid, "job.assigned", "message.acknowledged", 1), false},
		{"private_body", strings.Replace(valid, `"recipient_worker_id":"worker-one"`, `"recipient_worker_id":"worker-one","body":"PRIVATE"`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.body)
			})
			_, err := newClient(t, s).MessageEventsWithAssignments(t.Context(), "saved", 20, 0)
			if tc.valid && err != nil {
				t.Fatal(err)
			}
			if tc.valid {
				_, legacyErr := newClient(t, s).MessageEvents(t.Context(), "saved", 20, 0)
				checkError(t, legacyErr, "invalid_response")
			}
			if !tc.valid {
				checkError(t, err, "invalid_response")
			}
		})
	}
	// Ordinary message wire bytes keep their conversation key.
	message := waitEvent(7, "message.sent")
	encoded, err := json.Marshal(message.Payload)
	if err != nil || !strings.Contains(string(encoded), `"conversation_id":"conversation-one"`) {
		t.Fatal("ordinary message metadata changed", string(encoded), err)
	}
}

func TestAssignmentRecoveryFirstSnapshotCursorAcrossPaging(t *testing.T) {
	f := newMutationFixture(t)
	s := httptest.NewServer(f.handler)
	defer s.Close()
	receiver, sender := f.newClient(t, f.admin, f.recipient, s.URL), f.newClient(t, f.admin, f.sender, s.URL)
	before, err := receiver.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err = sender.SendMessage(t.Context(), fmt.Sprintf("recovery-msg-%d", i), client.SendMessageRequest{RecipientWorkerID: f.recipient, Body: "pending"}); err != nil {
			t.Fatal(err)
		}
	}
	job, err := sender.CreateJob(t.Context(), "recovery-job", client.CreateJobRequest{Title: "Assignment", WorkerID: f.recipient})
	if err != nil {
		t.Fatal(err)
	}
	first, err := receiver.InboxSnapshotWithAssignmentRecovery(t.Context(), client.PageOptions{Limit: 1}, client.InboxFilter{}, before.EventCursor)
	if err != nil || !first.Inbox.HasMore || len(first.Inbox.Items) != 1 {
		t.Fatal(first, err)
	}
	later, err := receiver.InboxSnapshot(t.Context(), client.PageOptions{Limit: 1, Cursor: first.Inbox.Cursor}, client.InboxFilter{})
	if err != nil || later.EventCursor == first.EventCursor {
		t.Fatal(later, err)
	}
	recovered, err := receiver.MessageEventsWithAssignments(t.Context(), first.EventCursor, 20, 0)
	if err != nil || len(recovered.Items) != 1 || recovered.Items[0].ResourceID != job.ID || recovered.Items[0].Type != "job.assigned" {
		t.Fatal(recovered, err)
	}
	stale, err := receiver.MessageEventsWithAssignments(t.Context(), later.EventCursor, 20, 0)
	if err != nil || len(stale.Items) != 0 {
		t.Fatal(stale, err)
	}
	_, err = receiver.MessageEvents(t.Context(), first.EventCursor, 20, 0)
	var failure *client.Error
	if !errors.As(err, &failure) || failure.Code != "validation_failed" {
		t.Fatal(err)
	}
	if _, err = receiver.InboxSnapshotWithAssignmentRecovery(t.Context(), client.PageOptions{Cursor: first.Inbox.Cursor}, client.InboxFilter{}, before.EventCursor); err == nil {
		t.Fatal("accepted assignment recovery on continuation")
	}
}

// A failed first page cannot be interpreted as successful recovery.
func TestAssignmentRecoveryExpiredAndScopedRefusal(t *testing.T) {
	f := newMutationFixture(t)
	s := httptest.NewServer(f.handler)
	defer s.Close()
	receiver, sender := f.newClient(t, f.admin, f.recipient, s.URL), f.newClient(t, f.admin, f.sender, s.URL)
	snapshot, err := receiver.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	job, err := sender.CreateJob(t.Context(), "expired-assignment", client.CreateJobRequest{Title: "Old assignment", WorkerID: f.recipient})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DB().Exec("UPDATE events SET created_at='2000-01-01T00:00:00Z' WHERE event_type='job.assigned' AND resource_id=?", job.ID); err != nil {
		t.Fatal(err)
	}
	page, err := receiver.MessageEventsWithAssignments(t.Context(), snapshot.EventCursor, 20, 0)
	var failure *client.Error
	if !errors.As(err, &failure) || failure.Code != "resync_required" || page.Cursor != "" || !strings.Contains(failure.Action, "assignment_after") {
		t.Fatal(page, err)
	}
	recovered, err := receiver.InboxSnapshotWithAssignmentRecovery(t.Context(), client.PageOptions{}, client.InboxFilter{}, snapshot.EventCursor)
	if !errors.As(err, &failure) || failure.Code != "resync_required" || recovered.EventCursor != "" {
		t.Fatal(recovered, err)
	}
	recovered, err = sender.InboxSnapshotWithAssignmentRecovery(t.Context(), client.PageOptions{}, client.InboxFilter{}, snapshot.EventCursor)
	if err == nil || recovered.EventCursor != "" {
		t.Fatal("another worker's recovery succeeded", recovered, err)
	}
	fresh, err := receiver.InboxSnapshot(t.Context(), client.PageOptions{}, client.InboxFilter{})
	if err != nil || fresh.EventCursor == "" {
		t.Fatal(fresh, err)
	}
}

func TestAssignmentWaitReconnectAndQuietTimeout(t *testing.T) {
	t.Run("reconnect", func(t *testing.T) {
		var streams atomic.Int64
		s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
			n := streams.Add(1)
			want := "saved"
			if n > 1 {
				want = "validated"
			}
			if r.URL.Query().Get("include_assignments") != "true" || r.URL.Query().Get("cursor") != want {
				t.Errorf("wrong selection/cursor %s", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				fmt.Fprint(w, waitFrame(waitPage("validated")), "event: message-events\nid: partial\ndata: {")
				return
			}
			event := waitEvent(9, "job.assigned")
			event.Payload.ConversationID = ""
			event.Payload.SenderWorkerID = nil
			fmt.Fprint(w, waitFrame(waitPage("recovered", event)))
		})
		page, err := newClient(t, s).WaitForMessagesWithAssignments(t.Context(), "saved", 1, 2)
		if err != nil || len(page.Items) != 1 || page.Items[0].Type != "job.assigned" || page.Cursor != "recovered" || streams.Load() != 2 {
			t.Fatal(page, err, streams.Load())
		}
	})
	t.Run("quiet", func(t *testing.T) {
		closed := make(chan struct{})
		s := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
			defer close(closed)
			if r.URL.Query().Get("include_assignments") != "true" {
				t.Error("missing explicit opt-in")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, waitFrame(waitPage("ready")), waitFrame(waitPage("handled", waitEvent(10, "message.seen"))))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})
		page, err := newClient(t, s).WaitForMessagesWithAssignments(t.Context(), "saved", 2, 1)
		if err != nil || !page.TimedOut || len(page.Items) != 0 || page.Cursor != "handled" {
			t.Fatal(page, err)
		}
		select {
		case <-closed:
		case <-time.After(time.Second):
			t.Fatal("quiet timeout retained connection")
		}
	})
}
