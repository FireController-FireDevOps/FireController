package mcpadapter_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestInboxMessageKindsRoundTrip(t *testing.T) {
	f := mutationFixture(t)
	service := httptest.NewServer(f.handler)
	defer service.Close()
	sender := connect(t, f.adapter(t, service.URL, f.sender), "")
	recipient := connect(t, f.adapter(t, service.URL, f.recipient), "")
	send := func(key, kind, replyTo string) client.MessageReceipt {
		t.Helper()
		args := map[string]any{"idempotency_key": key, "recipient_worker_id": f.recipient, "body": key}
		if kind != "" {
			args["kind"] = kind
		}
		if replyTo != "" {
			args["reply_to_message_id"] = replyTo
		}
		var receipt client.MessageReceipt
		decodeResult(t, call(t, sender, "inbox_send", args), &receipt)
		return receipt
	}
	delivery := func(id string) client.MessageDelivery {
		t.Helper()
		var value client.MessageDelivery
		decodeResult(t, call(t, sender, "inbox_delivery_read", map[string]any{"message_id": id}), &value)
		return value
	}
	var page client.InboxListPage
	report := send("default report", "", "")
	var selected client.Message
	decodeResult(t, call(t, recipient, "inbox_message_read", map[string]any{"message_id": report.ID}), &selected)
	if value := delivery(report.ID); selected.Kind != "report" || value.Kind != "report" || !value.Seen || value.Acknowledged {
		t.Fatalf("reading a report did not establish seen state: %+v %+v", selected, value)
	}
	decodeResult(t, call(t, recipient, "inbox_list", nil), &page)
	if len(page.Items) != 0 {
		t.Fatalf("read report is still pending: %+v", page)
	}

	question := send("open question", "question", "")
	followup := send("later report", "report", question.ID)
	var seen client.MessageReceipt
	decodeResult(t, call(t, recipient, "inbox_seen", map[string]any{"idempotency_key": "see-question", "message_id": question.ID}), &seen)
	decodeResult(t, call(t, recipient, "inbox_list", nil), &page)
	if page.OpenQuestions != 1 || !strings.Contains(page.Summary, "1 open question") || len(page.Items) != 2 || page.Items[0].ID != question.ID || page.Items[0].QuestionState != "open" {
		t.Fatalf("seen question missing from pending summary: %+v", page)
	}
	for _, tool := range []string{"inbox_seen_batch", "inbox_ack_batch"} {
		var batch client.MessageBatchReceipt
		decodeResult(t, call(t, recipient, tool, map[string]any{"idempotency_key": tool, "message_ids": []string{question.ID}}), &batch)
		if batch.Skipped != 1 || len(batch.SkippedIDs) != 1 || batch.SkippedIDs[0] != question.ID || batch.Changed != 0 {
			t.Fatalf("%s did not skip the open question: %+v", tool, batch)
		}
	}
	if result := call(t, recipient, "inbox_ack", map[string]any{"idempotency_key": "plain-question-ack", "message_id": question.ID}); !result.IsError {
		t.Fatal("plain acknowledgement closed the question")
	}
	var reply client.MessageReceipt
	decodeResult(t, call(t, recipient, "inbox_send", map[string]any{"idempotency_key": "answer-question", "recipient_worker_id": f.sender, "body": "Here is the answer.", "reply_to_message_id": followup.ID}), &reply)
	if value := delivery(question.ID); reply.ConversationID != question.ConversationID || value.Kind != "question" || value.QuestionState != "answered" || !value.Acknowledged || !value.Seen {
		t.Fatalf("reply to a later message did not answer the question: %+v %+v", reply, value)
	}

	obsolete := send("obsolete question", "question", "")
	args := map[string]any{"idempotency_key": "close-obsolete", "message_id": obsolete.ID, "close_reason": "  Resolved in a later handoff.  "}
	var closed, replay client.MessageReceipt
	decodeResult(t, call(t, recipient, "inbox_ack", args), &closed)
	decodeResult(t, call(t, recipient, "inbox_ack", args), &replay)
	value := delivery(obsolete.ID)
	if closed.Outcome != "closed" || replay != closed || value.QuestionState != "closed" || value.CloseReason != "Resolved in a later handoff." || !value.Acknowledged {
		t.Fatalf("obsolete close was not visible to the sender: %+v %+v", closed, value)
	}
}
