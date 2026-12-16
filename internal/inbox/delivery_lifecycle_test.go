package inbox

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDeliveryReadProjectsWorkflowSeparatelyFromReceipt(t *testing.T) {
	value := deliveryWorkflow{
		deliveryLifecycle: deliveryLifecycle{Kind: "question", QuestionState: "open"},
		messageDelivery:   messageDelivery{Seen: true, Acknowledged: true}, ReceiptRevision: 3,
	}
	if !value.deliveryLifecycle.valid("") {
		t.Fatal("receipt evidence must not erase open workflow state")
	}
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["question_state"] != "open" || wire["acknowledged"] != true || wire["receipt_revision"] != float64(3) {
		t.Fatalf("unexpected workflow or receipt projection: %s", body)
	}
	if _, exists := wire["close_reason"]; exists {
		t.Fatalf("unexpected closure reason: %s", body)
	}
}

func TestDeliveryReadValidatesExactRetainedLifecycle(t *testing.T) {
	for _, test := range []struct {
		state  deliveryLifecycle
		origin string
		valid  bool
	}{
		{deliveryLifecycle{Kind: "report"}, "", true},
		{deliveryLifecycle{Kind: "report"}, "controller", true},
		{deliveryLifecycle{Kind: "question", QuestionState: "answered"}, "", true},
		{deliveryLifecycle{Kind: "question", QuestionState: "closed", CloseReason: "Superseded"}, "", true},
		{deliveryLifecycle{Kind: "question", QuestionState: "closed", CloseReason: " "}, "", false},
		{deliveryLifecycle{Kind: "question", QuestionState: "closed", CloseReason: strings.Repeat("é", 257)}, "", false},
		{deliveryLifecycle{Kind: "question", QuestionState: "open"}, "controller", false},
		{deliveryLifecycle{Kind: "question", QuestionState: "open", CloseReason: "Unexpected"}, "", false},
		{deliveryLifecycle{Kind: "report", QuestionState: "open"}, "", false},
		{deliveryLifecycle{Kind: "unknown"}, "", false},
	} {
		if actual := test.state.valid(test.origin); actual != test.valid {
			t.Errorf("%+v origin %q: validity %v, want %v", test.state, test.origin, actual, test.valid)
		}
	}
}
