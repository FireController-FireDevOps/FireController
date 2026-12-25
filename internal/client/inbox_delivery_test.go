package client_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestMessageDeliveryClientReadOnlyNoticeAndIndependentQuestionState(t *testing.T) {
	notice := client.MessageDeliveryWorkflow{
		ID: "message-one", RecipientWorkerID: "worker-one", OriginKind: "controller",
		Kind: "report", ReceiptRevision: 1,
	}
	for _, sample := range []client.MessageDeliveryWorkflow{
		notice,
		{ID: "message-one", SenderWorkerID: "worker-two", RecipientWorkerID: "worker-one",
			Kind: "question", QuestionState: "open", Seen: true, Acknowledged: true, ReceiptRevision: 3},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/instance" {
				handshake(w)
				return
			}
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/project-one/messages/message-one/delivery" ||
				r.URL.RawQuery != "include_workflow=true" || r.Header.Get("X-FC-Inbox-Origin") != "controller-v1" ||
				r.Header.Get("X-FC-Worker") != "worker-one" || r.Header.Get("Idempotency-Key") != "" {
				t.Error("unexpected selected delivery request")
			}
			write(w, 200, sample)
		}))
		c := newClient(t, server)
		got, err := c.MessageDelivery(t.Context(), "message-one")
		server.Close()
		if err != nil || got != sample {
			t.Fatal(got, err)
		}
	}
}

func TestMessageDeliveryClientDoesNotInferMissingWorkflowReceipt(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		write(w, 200, map[string]any{
			"id": "message-one", "sender_worker_id": "worker-two", "recipient_worker_id": "worker-one",
			"seen": false, "acknowledged": false,
		})
	}))
	defer server.Close()
	_, err := newClient(t, server).MessageDelivery(t.Context(), "message-one")
	checkError(t, err, "invalid_response")
}

func TestRetainedRecipientReadersRejectMalformedIdentity(t *testing.T) {
	for _, recipient := range []string{"", " worker", "worker ", strings.Repeat("é", 128) + "x"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/instance" {
				handshake(w)
				return
			}
			if strings.Contains(r.URL.Path, "/conversations/") {
				write(w, 200, client.ConversationPage{ConversationID: "conversation-one", RootMessageID: "message-one", Items: []client.Message{{ID: "message-one", ConversationID: "conversation-one", SenderWorkerID: "worker-two", RecipientWorkerID: recipient, Body: "Body", CreatedAt: "2026-01-01T00:00:00Z"}}})
				return
			}
			write(w, 200, client.MessageDeliveryWorkflow{ID: "message-one", SenderWorkerID: "worker-two", RecipientWorkerID: recipient, Kind: "report", ReceiptRevision: 1})
		}))
		c := newClient(t, server)
		_, err := c.Conversation(t.Context(), "conversation-one", client.PageOptions{})
		checkError(t, err, "invalid_response")
		_, err = c.MessageDelivery(t.Context(), "message-one")
		checkError(t, err, "invalid_response")
		server.Close()
	}
}
