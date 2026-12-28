package client

import (
	"context"
	"strings"
	"unicode/utf8"
)

// Outbox reads one bounded page of messages sent by the bound worker.
// Recipient receipt state is never updated. Attention is incoming-only.
func (c *Client) Outbox(ctx context.Context, options PageOptions, filter InboxFilter) (Page[InboxItem], error) {
	worker, err := c.selectedWorker(nil)
	if err != nil || filter.Attention {
		return Page[InboxItem]{}, validation()
	}
	q, err := pageQuery(options)
	if err != nil {
		return Page[InboxItem]{}, err
	}
	if filter.Newest {
		q.Set("newest", "true")
	}
	if filter.Unread {
		q.Set("unread", "true")
	}
	if filter.Unacknowledged {
		q.Set("unacknowledged", "true")
	}
	var page Page[InboxItem]
	if err := c.get(ctx, c.projectPath("outbox", worker), q, true, &page); err != nil {
		return Page[InboxItem]{}, err
	}
	if !validPage(page, options) {
		return Page[InboxItem]{}, invalidResponse()
	}
	seen := map[string]bool{}
	for _, item := range page.Items {
		if seen[item.ID] || item.OriginKind != "" || item.Attention != nil || item.SenderWorkerID != worker || !validStoredMessageWorkerID(item.RecipientWorkerID) ||
			!validID(item.ID) || !validID(item.ConversationID) || !utf8.ValidString(item.Preview) || utf8.RuneCountInString(item.Preview) > 160 ||
			item.PreviewTruncated && utf8.RuneCountInString(item.Preview) != 160 || item.Acknowledged && !item.Seen ||
			!validTimestamp(item.CreatedAt) || filter.Unread && item.Seen || filter.Unacknowledged && item.Acknowledged {
			return Page[InboxItem]{}, invalidResponse()
		}
		seen[item.ID] = true
	}
	return page, nil
}

// Message reads the exact immutable body with project read permission. It
// neither reads the surrounding thread nor changes recipient receipt state.
func (c *Client) Message(ctx context.Context, id string) (Message, error) {
	if !validID(id) {
		return Message{}, validation()
	}
	var value Message
	if err := c.get(ctx, c.projectPath("messages", id), nil, true, &value); err != nil {
		return Message{}, err
	}
	originOK := value.OriginKind == "" && validStoredMessageWorkerID(value.SenderWorkerID)
	if value.OriginKind == "controller" {
		originOK = value.SenderWorkerID == "" && value.ReplyToMessageID == "" && !value.HistoricalImport
	}
	if !originOK || value.ID != id || !validID(value.ConversationID) || !validStoredMessageWorkerID(value.RecipientWorkerID) ||
		value.ReplyToMessageID != "" && (!validID(value.ReplyToMessageID) || value.ReplyToMessageID == id) ||
		!utf8.ValidString(value.Body) || strings.TrimSpace(value.Body) == "" || len(value.Body) > 16<<10 || !validTimestamp(value.CreatedAt) {
		return Message{}, invalidResponse()
	}
	return value, nil
}
