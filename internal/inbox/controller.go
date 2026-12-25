package inbox

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func originRead(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", core.InboxOriginHeader)
		next(w, r.WithContext(core.WithControllerInbox(r.Context(), core.RequestsControllerInbox(r))))
	}
}
func originFilter(ctx context.Context, filter string) string {
	if core.IncludesControllerInbox(ctx) {
		return filter + ":origin=controller-v1"
	}
	return filter
}
func originSQL(ctx context.Context, prefix string) string {
	if core.IncludesControllerInbox(ctx) {
		return ""
	}
	return " AND " + prefix + "origin_kind='worker'"
}
func wireOrigin(stored string) string {
	if stored == "worker" {
		return ""
	}
	return stored
}
func validMessageOrigin(origin, sender string) bool {
	return origin == "controller" && sender == "" || origin == "" && cleanID(sender) && utf8.ValidString(sender)
}

// Bound stored bytes before JSON parsing in every supported SQLite encoding.
var controllerNoticeSendEvidenceSelectSQL = `SELECT count(*),COALESCE(min(CASE
 WHEN typeof(payload_json)='text' AND octet_length(payload_json)<=` + strconv.Itoa(core.MaxEventPayloadBytes) + `*octet_length('a')
 AND typeof(sequence)='integer' AND sequence>0
 AND typeof(revision)='integer' AND revision=1
 AND typeof(created_at)='text' AND octet_length(created_at)<=64
 THEN CASE WHEN julianday(created_at) IS NOT NULL AND json_valid(payload_json)
 THEN json_extract(payload_json,'$.origin_kind') IS 'controller'
  AND json_extract(payload_json,'$.sender_worker_id') IS ''
  AND json_type(payload_json,'$.recipient_worker_id') IS 'text'
  AND (?1 IS NULL OR json_extract(payload_json,'$.recipient_worker_id') IS ?1)
  AND json_extract(payload_json,'$.conversation_id') IS ?2
 ELSE 0 END ELSE 0 END),0),
 max(CASE WHEN typeof(actor_id)='text' AND octet_length(actor_id)<=256 THEN actor_id END),
 max(CASE WHEN typeof(payload_json)='text' AND octet_length(payload_json)<=` + strconv.Itoa(core.MaxEventPayloadBytes) + `*octet_length('a') THEN payload_json END),
 max(CASE WHEN typeof(created_at)='text' AND octet_length(created_at)<=64 THEN created_at END)
 FROM (SELECT sequence,actor_id,revision,payload_json,created_at FROM events
       WHERE project_id=?3 AND resource_id=?4 AND event_type='message.sent'`

var controllerNoticeSendEvidenceSQL = controllerNoticeSendEvidenceSelectSQL + ` LIMIT 2)`

// An installed predecessor forward can be excluded from the original send
// proof only inside the installed handling boundary. Any later send makes
// the publication inconsistent, while the revision-one send stays unique.
var controllerForwardedNoticeSendEvidenceSQL = controllerNoticeSendEvidenceSelectSQL + ` AND (
        typeof(revision)<>'integer' OR revision<=1 OR
        sequence>(SELECT CAST(value AS INTEGER) FROM metadata WHERE key=?5)) LIMIT 2)`

// PublishControllerMessage is for trusted internal producers using the context
// and transaction of their owning Store write callback, so live hints follow
// commit. On a non-nil error, return it from the owning write callback so
// any staged notice rows and events are rolled back together.
// Keys must include a stable, producer-owned namespace; retries
// retain the same key across acting credentials. Empty ID with nil error means
// a retired recipient was skipped.
// Scope retains the actual service actor; it does not impersonate a worker.
func PublishControllerMessage(ctx context.Context, tx *sql.Tx, scope core.Scope, key, recipientWorkerID, body string) (string, error) {
	return publishControllerMessage(ctx, tx, scope, key, recipientWorkerID, body, true, nil)
}

// PublishControllerMessageOnce is for a trusted observation with an immutable
// project-wide event key but mutable presentation or routing. A replay keeps
// the first message body and recipient.
// Producers whose keys identify immutable content use PublishControllerMessage.
func PublishControllerMessageOnce(ctx context.Context, tx *sql.Tx, scope core.Scope, key, recipientWorkerID, body string) (string, error) {
	return publishControllerMessage(ctx, tx, scope, key, recipientWorkerID, body, false, nil)
}

// PublishControllerMessageForEvent binds a stable project-wide event key to
// immutable content. Resolve the current recipient only on first delivery;
// replay verifies the original message and leaves it with that recipient.
func PublishControllerMessageForEvent(ctx context.Context, tx *sql.Tx, scope core.Scope, key, body string, selectRecipient func() (string, error)) (string, error) {
	if selectRecipient == nil {
		return "", core.Fail("validation_failed", "Controller notification input is invalid.", 400)
	}
	return publishControllerMessage(ctx, tx, scope, key, "", body, true, selectRecipient)
}

func controllerMessageIdentifiers(identity ...string) (string, string) {
	framed, _ := json.Marshal(identity)
	digest := sha256.Sum256(framed)
	suffix := hex.EncodeToString(digest[:16])
	return "msg_" + suffix, "conv_" + suffix
}

// PublishNewControllerMessageAt writes the new immutable notice alongside a
// specifically timestamped receipt. A pre-existing ID cannot stand in for an
// atomic first publication. Existing unpinned producers keep their replay path.
func PublishNewControllerMessageAt(ctx context.Context, tx *sql.Tx, scope core.Scope, key, recipientWorkerID, body, stamp string) (string, error) {
	parsed, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || core.ReceiptTimestamp(parsed) != stamp || parsed.After(time.Now()) {
		return "", core.Fail("validation_failed", "An exact current receipt timestamp is required.", 400)
	}
	return publishControllerMessageAt(ctx, tx, scope, key, recipientWorkerID, body, true, nil, stamp)
}

func publishControllerMessage(ctx context.Context, tx *sql.Tx, scope core.Scope, key, recipientWorkerID, body string, matchBody bool, selectRecipient func() (string, error)) (string, error) {
	return publishControllerMessageAt(ctx, tx, scope, key, recipientWorkerID, body, matchBody, selectRecipient, "")
}

func publishControllerMessageAt(ctx context.Context, tx *sql.Tx, scope core.Scope, key, recipientWorkerID, body string, matchBody bool, selectRecipient func() (string, error), stamp string) (string, error) {
	matchRecipient := matchBody && selectRecipient == nil
	if ctx == nil || tx == nil || !cleanID(scope.ProjectID) || !validReplayActor(scope.PrincipalID) || selectRecipient == nil && !core.ValidMessageReplayID(recipientWorkerID) || len(key) < 1 || len(key) > 512 || !utf8.ValidString(key) || strings.TrimSpace(key) != key || strings.TrimSpace(body) == "" || len(body) > MaxBodyBytes || !utf8.ValidString(body) {
		return "", core.Fail("validation_failed", "Controller notification input is invalid.", 400)
	}
	if err := core.RequireCommitAwareWrite(ctx, tx); err != nil {
		return "", err
	}
	identity := []string{scope.ProjectID, recipientWorkerID, key}
	if !matchRecipient {
		identity = []string{scope.ProjectID, key}
	}
	id, conversation := controllerMessageIdentifiers(identity...)
	var storedConversation, storedRecipient, origin string
	var storedBody, storedCreatedAt, sender, reply sql.NullString
	var seen, acknowledged sql.NullBool
	var revision sql.NullInt64
	var validRoot bool
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN typeof(m.body)='text' AND octet_length(m.body)<=?*octet_length('a') THEN m.body END,
	 CASE WHEN typeof(m.created_at)='text' AND octet_length(m.created_at)<=128 THEN m.created_at END,
	 m.conversation_id,m.recipient_worker_id,m.origin_kind,m.sender_worker_id,m.reply_to_message_id,`+controllerRootValidSQL+`,
	 CASE WHEN typeof(s.seen)='integer' AND s.seen IN (0,1) THEN s.seen END,
	 CASE WHEN typeof(s.acknowledged)='integer' AND s.acknowledged IN (0,1) THEN s.acknowledged END,
	 CASE WHEN typeof(s.revision)='integer' THEN s.revision END
	 FROM inbox_messages m LEFT JOIN inbox_recipient_state s ON s.project_id=m.project_id AND s.message_id=m.id AND s.worker_id=m.recipient_worker_id
	 WHERE m.project_id=? AND m.id=?`, MaxBodyBytes, scope.ProjectID, id).Scan(&storedBody, &storedCreatedAt, &storedConversation, &storedRecipient, &origin, &sender, &reply, &validRoot, &seen, &acknowledged, &revision)
	if err == nil {
		if stamp != "" || storedConversation != conversation || origin != "controller" || sender.Valid || reply.Valid {
			return "", core.Fail("idempotency_conflict", "The Controller notification key already identifies different immutable content.", 409)
		}
		_, validTime := preparedMessageTime(storedCreatedAt.String)
		if !core.ValidMessageReplayID(storedRecipient) || !storedBody.Valid || !validStoredBody(storedBody.String) || !storedCreatedAt.Valid || !validTime {
			return "", core.Fail("storage_unavailable", "Stored Controller notification content is unavailable.", http.StatusInternalServerError)
		}
		if matchBody && storedBody.String != body {
			return "", core.Fail("idempotency_conflict", "The Controller notification key already identifies different immutable content.", 409)
		}
		baseline, err := storedReceiptForwardBaseline(ctx, tx, scope.ProjectID, id)
		if err != nil {
			return "", err
		}
		if baseline == 0 && matchRecipient && storedRecipient != recipientWorkerID {
			return "", core.Fail("idempotency_conflict", "The Controller notification key already identifies different immutable content.", 409)
		}
		if !validRoot || !seen.Valid || !acknowledged.Valid || !revision.Valid ||
			!validReceiptRevisionAtBaseline(origin, false, seen.Bool, acknowledged.Bool, revision.Int64, baseline) {
			return "", core.Fail("storage_unavailable", "Stored Controller notification delivery is unavailable.", http.StatusInternalServerError)
		}
		// The exact retry keeps the original actor and does not recreate history.
		// Installed forwarding changes delivery, not the original send proof.
		query := controllerNoticeSendEvidenceSQL
		args := []any{storedRecipient, conversation, scope.ProjectID, id}
		if baseline != 0 {
			query = controllerForwardedNoticeSendEvidenceSQL
			args[0] = nil
			args = append(args, NativeWorkerHandlingCutoverKey)
		}
		var total int
		var valid bool
		var sendActor, sendPayload, sendAt sql.NullString
		if err := tx.QueryRowContext(ctx, query, args...).Scan(&total, &valid, &sendActor, &sendPayload, &sendAt); err != nil {
			return "", err
		}
		_, timeErr := time.Parse(time.RFC3339Nano, sendAt.String)
		if total != 1 || !valid || !sendActor.Valid || !validReplayActor(sendActor.String) || !sendPayload.Valid || !validMessageSendEvidence(sendPayload.String) || !sendAt.Valid || timeErr != nil {
			return "", core.Fail("storage_unavailable", "Stored Controller notification delivery is unavailable.", http.StatusInternalServerError)
		}
		if baseline != 0 {
			var payload map[string]json.RawMessage
			var originalRecipient string
			if json.Unmarshal([]byte(sendPayload.String), &payload) != nil ||
				json.Unmarshal(payload["recipient_worker_id"], &originalRecipient) != nil || !core.ValidMessageReplayID(originalRecipient) {
				return "", core.Fail("storage_unavailable", "Stored Controller notification delivery is unavailable.", http.StatusInternalServerError)
			}
			if matchRecipient && originalRecipient != recipientWorkerID {
				return "", core.Fail("idempotency_conflict", "The Controller notification key already identifies different immutable content.", 409)
			}
		}
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if selectRecipient != nil {
		recipientWorkerID, err = selectRecipient()
		if err != nil || recipientWorkerID == "" {
			return "", err
		}
		if !core.ValidMessageReplayID(recipientWorkerID) {
			return "", core.Fail("validation_failed", "Controller notification input is invalid.", 400)
		}
	}
	if err = core.CheckActiveWorker(ctx, tx, scope.ProjectID, recipientWorkerID); err != nil {
		var failure *core.Error
		if stamp == "" && errors.As(err, &failure) && failure.Code == "worker_retired" {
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
	payload := map[string]string{"conversation_id": conversation, "recipient_worker_id": recipientWorkerID, "sender_worker_id": "", "origin_kind": "controller"}
	if stamp != "" {
		err = core.AppendEventAt(ctx, tx, scope, "message.sent", id, 1, payload, stamp)
	} else {
		err = core.AppendEvent(ctx, tx, scope, "message.sent", id, 1, payload)
	}
	if err != nil {
		return "", err
	}
	return id, nil
}
