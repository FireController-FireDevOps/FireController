package client

import (
	"context"
	"strings"
	"unicode/utf8"
)

// Message retrieves one selected message in the bound project. Full reads by a
// writable recipient mark their reports seen without expanding the thread.
func (c *Client) Message(ctx context.Context, id string) (Message, error) {
	if !validID(id) {
		return Message{}, validation()
	}
	var value Message
	if err := c.get(ctx, c.projectPath("messages", id), nil, true, &value); err != nil {
		return Message{}, err
	}
	if value.OriginKind == "controller" && value.ReplyToMessageID != "" {
		return Message{}, invalidResponse()
	}
	if !validMessageLifecycle(value.Kind, value.QuestionState, value.CloseReason, value.OriginKind) || !validRetirementForward(value.Forwarded, value.RecipientWorkerID) || value.ID != id || !validID(value.ConversationID) || !validMessageOrigin(value.OriginKind, value.SenderWorkerID) || value.OriginKind != "" && value.HistoricalImport || !validID(value.RecipientWorkerID) || value.ReplyToMessageID != "" && (!validID(value.ReplyToMessageID) || value.ReplyToMessageID == id) || !utf8.ValidString(value.Body) || strings.TrimSpace(value.Body) == "" || len(value.Body) > 16<<10 || !validTimestamp(value.CreatedAt) {
		return Message{}, invalidResponse()
	}
	return value, nil
}

// ValidMessageKind checks a kind explicitly supplied by a caller.
func ValidMessageKind(kind string) bool { return kind == "report" || kind == "question" }

// ValidCloseReason checks an obsolete close reason before transport I/O.
func ValidCloseReason(reason string) bool { return cleanText(strings.TrimSpace(reason), 512) }

func validMessageLifecycle(kind, state, reason string, origin MessageOrigin) bool {
	if kind == "report" {
		return state == "" && reason == ""
	}
	if kind != "question" || origin == "controller" {
		return false
	}
	switch state {
	case "open", "answered":
		return reason == ""
	case "closed":
		return cleanText(reason, 512)
	default:
		return false
	}
}
