package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// InboxMessageMaxBodyBytes is the shared sender and Controller-origin body limit.
const InboxMessageMaxBodyBytes = 16 << 10

func validControllerInboxID(value string) bool {
	return value != "" && value == strings.TrimSpace(value) && len(value) <= 256
}

// PublishControllerInboxMessage writes the fixed Controller-origin message,
// recipient state and message.sent event in the producer's existing
// transaction. It never acquires or exposes a writer or grants any authority.
// The caller must own the transaction and supply the actual service actor;
// this helper is not an authorized worker mutation. The once mode preserves
// the first immutable body when the same qualified notice is replayed.
func PublishControllerInboxMessage(ctx context.Context, tx *sql.Tx, scope Scope, key, recipientWorkerID, body string, once bool) (string, error) {
	return publishControllerInboxMessageAt(ctx, tx, scope, key, recipientWorkerID, body, once, "")
}

func publishControllerInboxMessageAt(ctx context.Context, tx *sql.Tx, scope Scope, key, recipientWorkerID, body string, once bool, stamp string) (string, error) {

	if ctx == nil || tx == nil || !validControllerInboxID(scope.ProjectID) || !validControllerInboxID(scope.PrincipalID) || !validControllerInboxID(recipientWorkerID) || len(key) < 1 || len(key) > 512 || !utf8.ValidString(key) || strings.TrimSpace(key) != key || strings.TrimSpace(body) == "" || len(body) > InboxMessageMaxBodyBytes || !utf8.ValidString(body) {
		return "", Fail("validation_failed", "Controller notification input is invalid.", 400)
	}
	id, conversation := ControllerInboxMessageIdentifiers(scope.ProjectID, recipientWorkerID, key)
	var storedBody, storedConversation, storedRecipient, origin string
	var sender, reply sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT m.body,m.conversation_id,`+InboxOriginalRecipientSQL("m")+`,m.origin_kind,m.sender_worker_id,m.reply_to_message_id FROM inbox_messages m WHERE m.project_id=? AND m.id=?`, scope.ProjectID, id).Scan(&storedBody, &storedConversation, &storedRecipient, &origin, &sender, &reply)
	if err == nil {
		// A timestamp-pinned first publication must create its complete notice;
		// an orphaned pre-existing ID cannot stand in for the atomic handoff.
		if stamp != "" {
			return "", Fail("idempotency_conflict", "The Controller notification key already identifies a notice.", 409)
		}
		if once && storedConversation == conversation && storedRecipient == recipientWorkerID && origin == "controller" && !sender.Valid && !reply.Valid {
			return id, nil
		}
		if storedBody != body || storedConversation != conversation || storedRecipient != recipientWorkerID || origin != "controller" || sender.Valid || reply.Valid {
			return "", Fail("idempotency_conflict", "The Controller notification key already identifies different immutable content.", 409)
		}
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err = CheckActiveWorker(ctx, tx, scope.ProjectID, recipientWorkerID); err != nil {
		var failure *Error
		if errors.As(err, &failure) && failure.Code == "worker_retired" {
			return "", nil
		}
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO inbox_conversations(project_id,id,root_message_id) VALUES(?,?,?)`, scope.ProjectID, conversation, id); err != nil {
		return "", err
	}
	messageStamp := stamp
	if messageStamp == "" {
		messageStamp = time.Now().UTC().Format(time.RFC3339Nano)
	}

	if _, err = tx.ExecContext(ctx, `INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at,origin_kind) VALUES(?,?,?,NULL,?,NULL,?,?,'controller')`, scope.ProjectID, id, conversation, recipientWorkerID, body, messageStamp); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO inbox_recipient_state(project_id,message_id,worker_id) VALUES(?,?,?)`, scope.ProjectID, id, recipientWorkerID); err != nil {
		return "", err
	}
	if err = appendEventAt(ctx, tx, scope, "message.sent", id, 1, stamp, map[string]string{"conversation_id": conversation, "recipient_worker_id": recipientWorkerID, "sender_worker_id": "", "origin_kind": "controller"}); err != nil {
		return "", err
	}
	return id, nil
}

// ControllerInboxMessageIdentifiers gives trusted inbox projections the same
// deterministic message and conversation IDs as the fixed producer.
func ControllerInboxMessageIdentifiers(project, recipient, key string) (string, string) {
	framed, _ := json.Marshal([]string{project, recipient, key})
	digest := sha256.Sum256(framed)
	suffix := hex.EncodeToString(digest[:16])
	return "msg_" + suffix, "conv_" + suffix
}

// Every delivery after the initial send is a retirement forwarding. The event
// retains the former recipient, actor and receipt for audit and snapshot proof.
const InboxForwardingEvent = `event_type='message.sent' AND revision>1`

// InboxOriginalRecipientSQL addresses immutable delivery provenance using a trusted
// inbox_messages alias. Imported graph proof uses the original participants.
func InboxOriginalRecipientSQL(alias string) string {
	return `COALESCE((SELECT json_extract(payload_json,'$.forwarded_from_worker_id') FROM events
	 WHERE project_id=` + alias + `.project_id AND resource_id=` + alias + `.id AND ` + InboxForwardingEvent +
		` ORDER BY revision LIMIT 1),` + alias + `.recipient_worker_id)`
}
