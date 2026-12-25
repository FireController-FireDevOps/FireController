package client

import (
	"context"
	"net/url"
	"strings"
)

type MessageDeliveryWorkflow struct {
	ID                string `json:"id"`
	SenderWorkerID    string `json:"sender_worker_id"`
	RecipientWorkerID string `json:"recipient_worker_id"`
	OriginKind        string `json:"origin_kind,omitempty"`
	HistoricalImport  bool   `json:"historical_import,omitempty"`
	Seen              bool   `json:"seen"`
	Acknowledged      bool   `json:"acknowledged"`
	ReceiptRevision   int64  `json:"receipt_revision"`
	Kind              string `json:"kind"`
	QuestionState     string `json:"question_state,omitempty"`
	CloseReason       string `json:"close_reason,omitempty"`
}

// MessageDelivery reads only the selected receipt and retained workflow metadata.
// A report-only server can reject the optional view; do not guess missing fields.
func (c *Client) MessageDelivery(ctx context.Context, id string) (MessageDeliveryWorkflow, error) {
	if !validID(id) {
		return MessageDeliveryWorkflow{}, validation()
	}
	var value MessageDeliveryWorkflow
	if err := c.get(ctx, c.projectPath("messages", id, "delivery"), url.Values{"include_workflow": {"true"}}, true, &value); err != nil {
		return MessageDeliveryWorkflow{}, err
	}
	if !validDeliveryWorkflow(value, id) {
		return MessageDeliveryWorkflow{}, invalidResponse()
	}
	return value, nil
}

func validDeliveryWorkflow(value MessageDeliveryWorkflow, id string) bool {
	if value.ID != id || !validStoredMessageWorkerID(value.RecipientWorkerID) || value.ReceiptRevision < 1 ||
		(value.Acknowledged && !value.Seen) {
		return false
	}
	switch value.OriginKind {
	case "":
		if !validStoredMessageWorkerID(value.SenderWorkerID) {
			return false
		}
	case "controller":
		if value.SenderWorkerID != "" || value.Kind != "report" || value.HistoricalImport {
			return false
		}
	default:
		return false
	}
	switch value.Kind {
	case "report":
		return value.QuestionState == "" && value.CloseReason == ""
	case "question":
		switch value.QuestionState {
		case "open", "answered":
			return value.CloseReason == ""
		case "closed":
			return strings.TrimSpace(value.CloseReason) != "" && len(value.CloseReason) <= 512
		}
	}
	return false
}
