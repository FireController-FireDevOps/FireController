package inbox

import (
	"database/sql"
	"errors"
	"net/http"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// readMessage reads one immutable body. A writable recipient's full report read
// settles its seen receipt under the same authority as the explicit seen call.
func (h *handler) readMessage(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	imports, err := importedMessagesInstalled(r.Context(), h.store.DB())
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var value message
	var forwarded retirementForward
	var controllerRootValid bool
	fields := []any{&value.ID, &value.ConversationID, &value.SenderWorkerID, &value.RecipientWorkerID, &value.ReplyToMessageID, &value.Body, &value.CreatedAt, &value.OriginKind, &controllerRootValid, &forwarded.FromWorkerID, &forwarded.ActorWorkerID, &forwarded.ActorID}
	err = h.store.DB().QueryRowContext(r.Context(), `SELECT m.id,m.conversation_id,COALESCE(m.sender_worker_id,''),m.recipient_worker_id,COALESCE(m.reply_to_message_id,''),m.body,m.created_at,m.origin_kind,
		CASE WHEN m.origin_kind='controller' THEN EXISTS (
			SELECT 1 FROM inbox_conversations c WHERE c.project_id=m.project_id AND c.id=m.conversation_id AND c.root_message_id=m.id
		) ELSE 1 END,`+forwardingProjection+`,`+messageKindProjection(imports)+`,m.outbox_state=1
		FROM inbox_messages m`+latestForwardingJoin+` WHERE m.project_id=? AND m.id=?`+originSQL(r.Context(), "m."), scope.ProjectID, r.PathValue("message_id")).Scan(append(append(fields, value.scanFields()...), &value.unseen)...)
	if err != nil {
		core.WriteError(w, selectedMessageReadError(err))
		return
	}
	if !controllerRootValid || !cleanID(value.ConversationID) || !utf8.ValidString(value.ConversationID) {
		core.WriteError(w, core.Fail("storage_unavailable", "Stored message conversation is unavailable.", http.StatusInternalServerError))
		return
	}
	value.OriginKind = wireOrigin(value.OriginKind)
	value.Forwarded = forwarded.marker()
	if !value.messageKindFields.valid(value.OriginKind) || !validMessageOrigin(value.OriginKind, value.SenderWorkerID) {
		core.WriteError(w, core.Fail("storage_unavailable", "Stored message origin is unavailable.", 500))
		return
	}
	if err := value.checkContent(); err != nil {
		core.WriteError(w, err)
		return
	}
	if err := h.markReadReports(r, scope, []message{value}); err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, value)
}

// A full read can mark a report seen. Verify its contents before changing
// delivery state, whether the caller opens one message or a conversation.
func (m *message) checkContent() error {
	if !validStoredBody(m.Body) {
		return core.Fail("storage_unavailable", "Stored message body is unavailable.", http.StatusInternalServerError)
	}
	if _, valid := preparedMessageTime(m.CreatedAt); !valid {
		return core.Fail("storage_unavailable", "Stored message timestamp is unavailable.", http.StatusInternalServerError)
	}
	return nil
}

type messageDelivery struct {
	messageKindFields
	OriginKind        string `json:"origin_kind,omitempty"`
	ID                string `json:"id"`
	SenderWorkerID    string `json:"sender_worker_id"`
	RecipientWorkerID string `json:"recipient_worker_id"`
	Seen              bool   `json:"seen"`
	Acknowledged      bool   `json:"acknowledged"`
}

// Delivery is an explicit project read, independent of the reading worker. A
// missing receipt is inconsistent storage, never evidence of an unread message.
func (h *handler) readDelivery(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	imports, err := importedMessagesInstalled(r.Context(), h.store.DB())
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var value messageDelivery
	var seen, acknowledged sql.NullBool
	fields := []any{&value.ID, &value.SenderWorkerID, &value.RecipientWorkerID, &seen, &acknowledged, &value.OriginKind}
	err = h.store.DB().QueryRowContext(r.Context(), `SELECT m.id,COALESCE(m.sender_worker_id,''),m.recipient_worker_id,s.seen,s.acknowledged,m.origin_kind,`+messageKindProjection(imports)+` FROM inbox_messages m LEFT JOIN inbox_recipient_state s ON s.project_id=m.project_id AND s.message_id=m.id AND s.worker_id=m.recipient_worker_id WHERE m.project_id=? AND m.id=?`+originSQL(r.Context(), "m."), scope.ProjectID, r.PathValue("message_id")).Scan(append(fields, value.scanFields()...)...)
	if err != nil {
		core.WriteError(w, selectedMessageReadError(err))
		return
	}
	value.OriginKind = wireOrigin(value.OriginKind)
	if !value.messageKindFields.valid(value.OriginKind) || !seen.Valid || !acknowledged.Valid || acknowledged.Bool && !seen.Bool || !cleanID(value.ID) || !utf8.ValidString(value.ID) || !validMessageOrigin(value.OriginKind, value.SenderWorkerID) || !cleanID(value.RecipientWorkerID) || !utf8.ValidString(value.RecipientWorkerID) {
		core.WriteError(w, core.Fail("storage_unavailable", "Stored message delivery is unavailable.", http.StatusInternalServerError))
		return
	}
	value.Seen, value.Acknowledged = seen.Bool, acknowledged.Bool
	core.WriteJSON(w, http.StatusOK, value)
}

// Keep selected body and delivery reads consistent without turning an ordinary
// missing resource into a storage failure.
func selectedMessageReadError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return missing(err)
	}
	return core.NormalizeStorageError(err)
}
