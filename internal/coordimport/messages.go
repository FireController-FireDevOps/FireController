package coordimport

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const messageSchemaSQL = `CREATE TABLE coordination_import_messages(project_id TEXT NOT NULL,source TEXT NOT NULL,source_key TEXT NOT NULL,message_id TEXT NOT NULL,conversation_id TEXT NOT NULL,reply_message_id TEXT NOT NULL,import_revision INTEGER NOT NULL,item_sha256 TEXT NOT NULL,source_sha256 TEXT NOT NULL,item_json TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(project_id,source,source_key),UNIQUE(project_id,message_id),FOREIGN KEY(project_id,message_id) REFERENCES inbox_messages(project_id,id),FOREIGN KEY(project_id,conversation_id) REFERENCES inbox_conversations(project_id,id),FOREIGN KEY(project_id,import_revision) REFERENCES coordination_import_batches(project_id,revision) DEFERRABLE INITIALLY DEFERRED);`

// MessageSchemaSQL returns the current message provenance table definition.
func MessageSchemaSQL() string { return messageSchemaSQL }

type retainedMessage struct {
	item                    inbox.PreparedMessage
	id, conversation, reply string
	revision                int64
}

func readSnapshotMessage(ctx context.Context, q SnapshotReader, project, source, key string, snapshotTx *sql.Tx, inboxVersion int) (retainedMessage, error) {
	return readRetainedMessage(ctx, q, project, source, key, snapshotTx, inboxVersion)
}

func readRetainedMessage(ctx context.Context, q SnapshotReader, project, source, key string, snapshotTx *sql.Tx, inboxVersion int) (retainedMessage, error) {
	var v retainedMessage
	var id, conversation, reply, body, hash sql.NullString
	err := q.QueryRowContext(ctx, `SELECT
		CASE WHEN typeof(message_id)='text' AND length(CAST(message_id AS BLOB))<=128*`+importStorageTextScale+` THEN message_id END,
		CASE WHEN typeof(conversation_id)='text' AND length(CAST(conversation_id AS BLOB))<=128*`+importStorageTextScale+` THEN conversation_id END,
		CASE WHEN typeof(reply_message_id)='text' AND length(CAST(reply_message_id AS BLOB))<=128*`+importStorageTextScale+` THEN reply_message_id END,
		CASE WHEN typeof(item_json)='text' AND length(CAST(item_json AS BLOB))<=262144*`+importStorageTextScale+` THEN item_json END,
		CASE WHEN typeof(item_sha256)='text' AND length(CAST(item_sha256 AS BLOB))=64*`+importStorageTextScale+` THEN item_sha256 END,import_revision
		FROM coordination_import_messages WHERE project_id COLLATE BINARY=? AND source COLLATE BINARY=? AND source_key COLLATE BINARY=?`, project, source, key).Scan(&id, &conversation, &reply, &body, &hash, &v.revision)
	if err != nil {
		return v, err
	}
	if !id.Valid || !conversation.Valid || !reply.Valid || !body.Valid || !hash.Valid {
		return v, conflict()
	}
	v.id, v.conversation, v.reply = id.String, conversation.String, reply.String
	if err := verifyRetainedMapping(project, source, key, body.String, hash.String, &v); err != nil {
		return v, retainedMessageValidationError(err)
	}
	switch {
	case snapshotTx != nil:
		err = inbox.ValidatePreparedMessageSnapshotEdge(ctx, snapshotTx, project, v.id, v.conversation, v.reply, v.item, inboxVersion)
	default:
		err = inbox.ValidatePreparedMessageSnapshotAtVersion(ctx, q, project, v.id, v.conversation, v.reply, v.item, inboxVersion)
	}
	if err != nil {
		// Only the provenance lookup's ErrNoRows means a new selection. A mapped
		// message with missing native rows is corruption, never a fresh import.
		return v, retainedMessageValidationError(err)
	}
	return v, nil
}

func retainedMessageValidationError(err error) error {
	var failure *core.Error
	if errors.Is(err, sql.ErrNoRows) || errors.As(err, &failure) && failure.Code == "validation_failed" {
		return conflict()
	}
	return err
}

func verifyRetainedMapping(project, source, key, body, hash string, v *retainedMessage) error {
	if v.revision < 1 || len(body) > 262144 || strictjson.Decode([]byte(body), &v.item) != nil || v.item.SourceKey != key || digest([]byte(body)) != hash || v.id != resourceID(project, source, "message", "", key) {
		return conflict()
	}
	item, err := inbox.NormalizePreparedMessage(v.item)
	if err != nil {
		return err
	}
	normalized, _ := json.Marshal(item)
	if string(normalized) != body {
		return conflict()
	}
	if item.ReplyToSourceKey == "" {
		if v.reply != "" || v.conversation != resourceID(project, source, "conversation", "", key) {
			return conflict()
		}
	} else if v.reply != resourceID(project, source, "message", "", item.ReplyToSourceKey) {
		return conflict()
	}
	return nil
}
