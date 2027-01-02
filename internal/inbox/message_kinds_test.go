package inbox_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func (f *fixture) sendQuestion(sender, recipient, reply string) receipt {
	f.t.Helper()
	return f.sendQuestionBody(sender, recipient, reply, "Fixture question?")
}

func (f *fixture) sendQuestionBody(sender, recipient, reply, body string) receipt {
	f.t.Helper()
	var result receipt
	decode(f.t, f.request("POST", f.path(f.a, "messages"), f.clientA, sender, core.NewID("test"), map[string]string{
		"recipient_worker_id": recipient, "kind": "question", "body": body, "reply_to_message_id": reply,
	}), http.StatusCreated, &result)
	return result
}

func TestMessageKindLifecycle(t *testing.T) {
	f := setup(t)
	read := func(id, token, worker, suffix string) item {
		t.Helper()
		var m item
		decode(t, f.request("GET", f.path(f.a, "messages/"+id+suffix), token, worker, "", nil), http.StatusOK, &m)
		return m
	}
	pending := func() []item { return f.inbox(f.a, f.clientA, f.recipient, "?unacknowledged=true").Items }
	report := f.send(f.a, f.clientA, f.sender, f.recipient, "Fixture report", "", "")
	q := f.sendQuestion(f.sender, f.recipient, report.ID)
	if got := pending(); len(got) != 2 || got[0].Kind != "report" || got[1].Kind != "question" || got[1].QuestionState != "open" {
		t.Fatalf("incorrect initial pending inbox: %+v", got)
	}
	read(report.ID, f.readonly, f.recipient, "")
	read(report.ID, f.clientA, f.sender, "")
	read(q.ID, f.clientA, f.recipient, "")
	if got := pending(); len(got) != 2 || got[0].Seen || got[1].Seen {
		t.Fatalf("non-recipient, read-only, or question reads changed receipts: %+v", got)
	}
	read(report.ID, f.clientA, f.recipient, "")
	if got := read(report.ID, f.clientA, f.sender, "/delivery"); !got.Seen || got.Acknowledged || len(pending()) != 1 {
		t.Fatalf("full report read did not clear only pending attention: %+v", got)
	}
	if got := f.transition(f.a, f.clientA, f.recipient, report.ID, "ack", ""); got.Outcome != "acknowledged" {
		t.Fatalf("explicit report ack no longer works: %+v", got)
	}
	for _, action := range []string{"seen", "ack"} {
		var bulk struct {
			Changed, Skipped int
			SkippedIDs       []string `json:"skipped_ids"`
		}
		decode(t, f.request("POST", f.path(f.a, "messages/"+action), f.clientA, f.recipient, core.NewID("test"), map[string]any{"message_ids": []string{q.ID}}), http.StatusOK, &bulk)
		if bulk.Changed != 0 || bulk.Skipped != 1 || len(bulk.SkippedIDs) != 1 || bulk.SkippedIDs[0] != q.ID {
			t.Fatalf("bulk %s did not skip the open question: %+v", action, bulk)
		}
	}
	f.transition(f.a, f.clientA, f.recipient, q.ID, "seen", "")
	if got := pending(); len(got) != 1 || !got[0].Seen || got[0].QuestionState != "open" {
		t.Fatalf("a seen open question must stay pending: %+v", got)
	}
	var digest inbox.WakeDigest
	decode(t, f.request("GET", f.path(f.a, "inbox/"+f.recipient+"/wake-digest"), f.clientA, f.recipient, "", nil), http.StatusOK, &digest)
	if digest.Pending != 1 || digest.OpenQuestions != 1 {
		t.Fatalf("wake did not count the open question: %+v", digest)
	}
	ackPath := f.path(f.a, "messages/"+q.ID+"/ack")
	errorCode(t, f.request("POST", ackPath, f.clientA, f.recipient, "no-close-reason", struct{}{}), http.StatusConflict, "question_requires_resolution")
	for _, invalid := range []string{" \n\t ", strings.Repeat("é", 257)} {
		errorCode(t, f.request("POST", ackPath, f.clientA, f.recipient, core.NewID("test"), map[string]string{"close_reason": invalid}), http.StatusBadRequest, "validation_failed")
	}
	errorCode(t, f.request("POST", ackPath, f.clientA, f.sender, "wrong-close-actor", map[string]string{"close_reason": "obsolete"}), http.StatusForbidden, "forbidden")
	peer := f.create(f.path(f.a, "workers"), map[string]string{"worker_type": "permanent", "name": "A third participant"}, "")
	f.send(f.a, f.clientA, f.recipient, peer, "Reply addressed to another worker", q.ID, "")
	f.send(f.a, f.clientA, peer, f.sender, "Answer from a different worker", q.ID, "")
	f.send(f.a, f.clientA, f.recipient, f.sender, "Reply to earlier report", report.ID, "")
	if got := pending(); len(got) != 1 {
		t.Fatalf("unrelated replies closed the question: %+v", got)
	}
	later := f.send(f.a, f.clientA, f.sender, f.recipient, "Follow-up report", q.ID, "")
	q2 := f.sendQuestion(f.sender, f.recipient, later.ID)
	f.send(f.a, f.clientA, f.recipient, f.sender, "Answer in the thread", later.ID, "same-answer-key")
	if got := read(q.ID, f.clientA, f.sender, "/delivery"); got.QuestionState != "answered" || !got.Seen || !got.Acknowledged || got.CloseReason != "" {
		t.Fatalf("reply did not settle the earlier question: %+v", got)
	}
	var answered receipt
	decode(t, f.request("POST", ackPath, f.clientA, f.recipient, "ack-after-answer", struct{}{}), http.StatusOK, &answered)
	if got := read(q.ID, f.clientA, f.sender, "/delivery"); answered.Outcome != "unchanged" || got.QuestionState != "answered" || got.CloseReason != "" {
		t.Fatalf("acknowledging an answered question changed it: %+v, %+v", answered, got)
	}
	if got := read(q2.ID, f.clientA, f.sender, "/delivery"); got.QuestionState != "open" {
		t.Fatalf("reply closed a question newer than its target: %+v", got)
	}
	closeBody := map[string]string{"close_reason": "  The work was superseded. "}
	for _, replay := range []string{"close-once", "close-once", "close-again"} {
		var r receipt
		decode(t, f.request("POST", f.path(f.a, "messages/"+q2.ID+"/ack"), f.clientA, f.recipient, replay, closeBody), http.StatusOK, &r)
		if (replay == "close-once" && r.Outcome != "closed") || (replay == "close-again" && r.Outcome != "unchanged") {
			t.Fatalf("wrong close/replay receipt: %+v", r)
		}
	}
	if got := read(q2.ID, f.clientA, f.sender, "/delivery"); got.QuestionState != "closed" || got.CloseReason != "The work was superseded." {
		t.Fatalf("sender cannot see the closure: %+v", got)
	}
	var thread page
	decode(t, f.request("GET", f.path(f.a, "conversations/"+q2.ConversationID), f.clientA, f.recipient, "", nil), http.StatusOK, &thread)
	if len(pending()) != 0 {
		t.Fatal("the full recipient thread did not clear the follow-up report")
	}
	for _, m := range thread.Items {
		if m.ID == q2.ID && m.CloseReason != "The work was superseded." {
			t.Fatalf("thread lost the closure: %+v", m)
		}
	}
	if err := inbox.ValidateSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatalf("backup validation rejected message lifecycle: %v", err)
	}
}

func TestBulkThroughSkipsQuestionsWithoutBlockingReports(t *testing.T) {
	f := setup(t)
	root := f.sendQuestion(f.sender, f.recipient, "")
	// Seed enough open questions to obstruct the ordinary batch page, but keep
	// the test cheap by inserting independent receipts in one fixture statement.
	if _, err := f.store.DB().Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?)
 INSERT INTO inbox_messages (project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at,kind,question_state)
 SELECT ?,printf('fixture_question_%d',i),?,?,?,?,'fixture','2026-12-13T00:00:00Z','question','open' FROM n`, inbox.MaxBatchReceipts, f.a, root.ConversationID, f.sender, f.recipient, root.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO inbox_recipient_state(project_id,message_id,worker_id)
 SELECT project_id,id,recipient_worker_id FROM inbox_messages WHERE project_id=? AND id LIKE 'fixture_question_%'`, f.a); err != nil {
		t.Fatal(err)
	}
	report := f.send(f.a, f.clientA, f.sender, f.recipient, "Report behind questions", "", "")
	var got struct {
		Changed, Skipped int
		IDs              []string
		SkippedIDs       []string `json:"skipped_ids"`
		More             bool
	}
	decode(t, f.request("POST", f.path(f.a, "messages/ack"), f.clientA, f.recipient, "catch-up", map[string]string{"through_message_id": report.ID}), http.StatusOK, &got)
	if got.Changed != 1 || len(got.IDs) != 1 || got.IDs[0] != report.ID || got.Skipped != inbox.MaxBatchReceipts+1 || len(got.SkippedIDs) != inbox.MaxBatchReceipts || got.More {
		t.Fatalf("through ack got %d changed, %d skipped, %d sampled, more=%t", got.Changed, got.Skipped, len(got.SkippedIDs), got.More)
	}
}
