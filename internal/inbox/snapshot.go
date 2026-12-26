package inbox

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func inboxDefinition(sql string) string {
	sql = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(sql), ";"))
	// SQLite strips IF NOT EXISTS when storing CREATE statements and quotes
	// a table name after ALTER TABLE RENAME. Canonicalize these header forms
	// only: the exact body (including defaults) is part of the backup format.
	for _, header := range []string{"CREATE TABLE ", "CREATE INDEX "} {
		if rest, ok := strings.CutPrefix(sql, header); ok {
			rest = strings.TrimPrefix(rest, "IF NOT EXISTS ")
			if header == "CREATE TABLE " && strings.HasPrefix(rest, `"inbox_messages" (`) {
				rest = "inbox_messages" + rest[len(`"inbox_messages"`):]
			}
			return header + rest
		}
	}
	return sql
}

// ValidateSnapshot checks retained origin/receipt/conversation authority without
// migrating old bundles or manufacturing delivery events for imported workers.
func ValidateSnapshot(ctx context.Context, q queryer) error {
	invalid := func() error {
		return core.Fail("storage_unavailable", "Stored inbox origins or conversation references are unavailable.", 500)
	}
	if err := validateOutboxProjection(ctx, q); err != nil {
		return invalid()
	}

	// Check canonical JSON before asking SQLite to compare members. The
	// producer emits bounded, unique-key objects; replay decodes them in Go.
	// An ambiguous document cannot supply integrity evidence in either view.
	if err := validateRetainedInboxEventJSON(ctx, q); err != nil {
		return invalid()
	}
	origin := "m.origin_kind"
	// The feed selects events by a retained recipient, even in Inbox 1.
	// Recipient-less legacy worker events are intentionally not replayable.
	query := `SELECT EXISTS(SELECT 1 FROM inbox_conversations c LEFT JOIN inbox_messages r ON r.project_id=c.project_id AND r.id=c.root_message_id WHERE r.id IS NULL OR r.conversation_id<>c.id OR r.reply_to_message_id IS NOT NULL)
 OR EXISTS(SELECT 1 FROM inbox_recipient_state r WHERE typeof(r.revision)<>'integer' OR r.revision<1)
 OR EXISTS(SELECT 1 FROM inbox_messages m LEFT JOIN inbox_conversations c ON c.project_id=m.project_id AND c.id=m.conversation_id WHERE c.id IS NULL OR NOT EXISTS(SELECT 1 FROM inbox_recipient_state s WHERE s.project_id=m.project_id AND s.message_id=m.id AND s.worker_id=m.recipient_worker_id)
 OR EXISTS(SELECT 1 FROM inbox_recipient_state s WHERE s.project_id=m.project_id AND s.message_id=m.id AND s.worker_id<>m.recipient_worker_id)
 OR (m.kind='question' AND (m.question_state='open')=(m.outbox_state=3))
 OR (` + origin + `='worker' AND m.sender_worker_id IS NULL)
 OR (` + origin + `='controller' AND (m.sender_worker_id IS NOT NULL OR m.reply_to_message_id IS NOT NULL OR c.root_message_id<>m.id OR EXISTS(SELECT 1 FROM inbox_messages x WHERE x.project_id=m.project_id AND x.conversation_id=m.conversation_id AND x.id<>m.id)))
 OR (` + origin + ` NOT IN ('worker','controller'))
 OR (m.reply_to_message_id IS NULL AND m.id<>c.root_message_id)
 OR (m.reply_to_message_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM inbox_messages p WHERE p.project_id=m.project_id AND p.id=m.reply_to_message_id AND p.conversation_id=m.conversation_id AND p.sequence<m.sequence)))
`
	var bad bool
	if err := q.QueryRowContext(ctx, query).Scan(&bad); err != nil || bad {
		return invalid()
	}
	// A delivery's recipient is current until the next forwarding. Historic
	// receipt events apply to the former recipient at that cutover.
	err := q.QueryRowContext(ctx, `WITH origins AS MATERIALIZED (
 SELECT e.project_id,e.resource_id,count(*) AS total
 FROM events e CROSS JOIN inbox_messages m ON m.project_id=e.project_id AND m.id=e.resource_id
 WHERE e.event_type='message.sent' AND e.revision=1 AND m.origin_kind='controller'
 GROUP BY e.project_id,e.resource_id
 )
 SELECT EXISTS(SELECT 1 FROM inbox_messages m LEFT JOIN origins o ON o.project_id=m.project_id AND o.resource_id=m.id
  WHERE m.origin_kind='controller' AND coalesce(o.total,0)<>1)
 OR EXISTS(SELECT 1 FROM events e
  LEFT JOIN inbox_messages m ON m.project_id=e.project_id AND m.id=e.resource_id
  LEFT JOIN inbox_recipient_state r ON r.project_id=m.project_id AND r.message_id=m.id AND r.worker_id=m.recipient_worker_id
  LEFT JOIN events f ON f.sequence=(SELECT sequence FROM events WHERE `+forwardingEvent+`
   AND project_id=e.project_id AND resource_id=e.resource_id AND revision>e.revision ORDER BY revision LIMIT 1)
  WHERE e.event_type IN ('message.sent','message.seen','message.acknowledged')
  AND (json_extract(e.payload_json,'$.recipient_worker_id') IS NOT NULL
   OR m.origin_kind='controller' OR json_type(e.payload_json,'$.origin_kind') IS NOT NULL
   OR (e.event_type='message.sent' AND e.revision>1))
  AND (m.id IS NULL OR typeof(e.revision)<>'integer' OR e.revision<1 OR r.revision<e.revision
   OR json_extract(e.payload_json,'$.recipient_worker_id') IS NOT CASE WHEN f.sequence IS NULL THEN m.recipient_worker_id ELSE json_extract(f.payload_json,'$.forwarded_from_worker_id') END
   OR json_extract(e.payload_json,'$.conversation_id') IS NOT m.conversation_id
   OR (m.origin_kind='worker' AND json_type(e.payload_json,'$.origin_kind') IS NOT NULL)
   OR (m.origin_kind='controller' AND json_extract(e.payload_json,'$.origin_kind') IS NOT 'controller')
   OR (e.event_type='message.sent' AND json_extract(e.payload_json,'$.sender_worker_id') IS NOT coalesce(m.sender_worker_id,''))
   OR (e.event_type<>'message.sent' AND m.origin_kind='controller' AND json_extract(e.payload_json,'$.sender_worker_id') IS NOT NULL)
   OR (e.event_type<>'message.sent' AND f.sequence IS NULL AND (r.seen IS NOT 1 OR (e.event_type='message.acknowledged' AND r.acknowledged IS NOT 1)))
   OR (e.event_type<>'message.sent' AND f.sequence IS NOT NULL AND (e.event_type='message.acknowledged' OR json_type(f.payload_json,'$.previously_seen') IS NOT 'true'))
   OR (e.event_type='message.sent' AND e.revision>1 AND (
       json_type(e.payload_json,'$.previously_seen') IS NULL OR json_type(e.payload_json,'$.previously_seen') NOT IN ('true','false')
       OR NOT EXISTS(SELECT 1 FROM workers w WHERE w.project_id=e.project_id AND w.id=json_extract(e.payload_json,'$.forwarded_from_worker_id'))
       OR json_extract(e.payload_json,'$.forwarded_from_worker_id')=json_extract(e.payload_json,'$.recipient_worker_id')
       OR json_type(e.payload_json,'$.forwarded_by_worker_id') IS NOT 'text'
       OR (json_extract(e.payload_json,'$.forwarded_by_worker_id')<>'' AND NOT EXISTS(
        SELECT 1 FROM workers w WHERE w.project_id=e.project_id AND w.id=json_extract(e.payload_json,'$.forwarded_by_worker_id')))))
  ))
 OR EXISTS(SELECT 1 FROM inbox_messages x CROSS JOIN inbox_messages p ON p.project_id=x.project_id AND p.id=x.reply_to_message_id WHERE p.origin_kind='controller')`).Scan(&bad)
	if err != nil || bad {
		return invalid()
	}
	return nil
}

func validateOutboxProjection(ctx context.Context, q queryer) error {
	for _, obj := range []struct{ kind, name, table, sql string }{
		{"index", "inbox_sender_unread_page", "inbox_messages", outboxUnreadIndexSQL},
		{"index", "inbox_sender_unacknowledged_page", "inbox_messages", outboxUnacknowledgedIndexSQL},
		{"trigger", "inbox_outbox_receipt_insert", "inbox_recipient_state", outboxInsertTriggerSQL},
		{"trigger", "inbox_outbox_receipt_update", "inbox_recipient_state", outboxUpdateTriggerSQL},
		{"trigger", "inbox_outbox_receipt_delete", "inbox_recipient_state", outboxDeleteTriggerSQL},
	} {
		var ddl string
		if q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(sql AS BLOB))<=16384 THEN sql END FROM sqlite_schema WHERE type=? AND name=? AND tbl_name=?`, obj.kind, obj.name, obj.table).Scan(&ddl) != nil || inboxDefinition(ddl) != inboxDefinition(obj.sql) {
			return core.Fail("storage_unavailable", "Stored inbox outbox state is inconsistent with recipient receipts or its schema.", 500)
		}
	}
	var bad bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM inbox_messages m WHERE m.outbox_state IS NOT `+outboxExpectedFromReceipt+`)`).Scan(&bad); err != nil || bad {
		return core.Fail("storage_unavailable", "Stored inbox outbox state is inconsistent with recipient receipts or its schema.", 500)
	}
	return nil
}

// Each retained payload remains within the event producer's byte bound.
// Read one row at a time, including recipient-less legacy audit records;
// these need not have replay fields but still require unambiguous JSON.
func validateRetainedInboxEventJSON(ctx context.Context, q queryer) error {
	rows, err := q.QueryContext(ctx, `SELECT CASE WHEN length(CAST(payload_json AS BLOB)) <= 4096 THEN payload_json END,
 CASE WHEN length(CAST(payload_json AS BLOB)) <= 4096 AND json_valid(payload_json) THEN json_extract(payload_json,'$.recipient_worker_id') IS NOT NULL ELSE 0 END,
 CASE WHEN length(CAST(actor_id AS BLOB))<=128 THEN actor_id ELSE '' END,
 CASE WHEN length(CAST(created_at AS BLOB))<=64 THEN created_at ELSE '' END
 FROM events WHERE event_type IN ('message.sent','message.seen','message.acknowledged')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var payload, actor, timestamp string
		var replayable bool
		if err := rows.Scan(&payload, &replayable, &actor, &timestamp); err != nil {
			return err
		}
		object := strings.TrimSpace(payload)
		if len(object) == 0 || object[0] != '{' {
			return strictjson.ErrSyntax
		}
		if err := strictjson.Validate([]byte(payload)); err != nil {
			return err
		}
		if replayable {
			if _, err := time.Parse(time.RFC3339Nano, timestamp); err != nil || !validReplayActor(actor) {
				return strictjson.ErrSyntax
			}
		}
	}
	return rows.Err()
}

// Keep actor identifiers consistent with the message event client grammar.
func validReplayActor(value string) bool {
	if value == "" || len(value) > 128 || !utf8.ValidString(value) || value == "." || value == ".." || strings.ContainsAny(value, "/\\%?#") {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}
