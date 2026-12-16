package inbox

import (
	"strings"
	"unicode/utf8"
)

type deliveryWorkflow struct {
	messageDelivery
	deliveryLifecycle
	ReceiptRevision int64 `json:"receipt_revision"`
}

// deliveryLifecycle projects a retained workflow state independently of the
// recipient receipt. Reading or acknowledging delivery does not answer a question.
// The report-only startup and write guards remain unchanged.
type deliveryLifecycle struct {
	Kind          string `json:"kind"`
	QuestionState string `json:"question_state,omitempty"`
	CloseReason   string `json:"close_reason,omitempty"`
}

func (d deliveryLifecycle) valid(origin string) bool {
	switch d.Kind {
	case "report":
		return d.QuestionState == "" && d.CloseReason == ""
	case "question":
		// Worker origin is represented by an omitted value on the wire.
		if origin != "" {
			return false
		}
		switch d.QuestionState {
		case "open", "answered":
			return d.CloseReason == ""
		case "closed":
			return len(d.CloseReason) <= 512 && utf8.ValidString(d.CloseReason) &&
				strings.TrimSpace(d.CloseReason) != ""
		}
	}
	return false
}
