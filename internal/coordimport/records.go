// Package coordimport checks the job and message records kept by the removed
// coordination import. Nothing writes new ones; backups still verify them.
package coordimport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, "coordination_import", core.ImportRevisionStep)
}

func conflict() error {
	return core.Fail("coordination_import_conflict", "A stored coordination import record does not match what it created.", 409)
}
func digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func validHash(s string) bool   { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }

func resourceID(project, source, kind, parent, key string) string {
	body, _ := json.Marshal([]string{project, source, kind, parent, key})
	return kind + "_" + digest(body)[:32]
}

type retainedMessage struct {
	item                    inbox.PreparedMessage
	id, conversation, reply string
}

func readMessage(ctx context.Context, q SnapshotReader, project, source, key string) (retainedMessage, error) {
	var v retainedMessage
	var body, hash string
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(message_id AS BLOB))<=128 THEN message_id END,CASE WHEN length(CAST(conversation_id AS BLOB))<=128 THEN conversation_id END,CASE WHEN length(CAST(reply_message_id AS BLOB))<=128 THEN reply_message_id END,CASE WHEN length(CAST(item_json AS BLOB))<=262144 THEN item_json END,CASE WHEN length(CAST(item_sha256 AS BLOB))=64 THEN item_sha256 END FROM coordination_import_messages WHERE project_id COLLATE BINARY=? AND source COLLATE BINARY=? AND source_key COLLATE BINARY=?`, project, source, key).Scan(&v.id, &v.conversation, &v.reply, &body, &hash)
	if err != nil {
		return v, err
	}
	if strictjson.Decode([]byte(body), &v.item) != nil || v.item.SourceKey != key || digest([]byte(body)) != hash || v.id != resourceID(project, source, "message", "", key) {
		return v, conflict()
	}
	item, err := inbox.NormalizePreparedMessage(v.item)
	if err != nil {
		return v, err
	}
	normalized, _ := json.Marshal(item)
	if string(normalized) != body {
		return v, conflict()
	}
	err = inbox.ValidatePreparedMessageSnapshot(ctx, q, project, v.id, v.conversation, v.reply, v.item)
	if err != nil {
		// A mapped message with missing native rows is corruption.
		if errors.Is(err, sql.ErrNoRows) {
			return v, conflict()
		}
		return v, err
	}
	if item.ReplyToSourceKey == "" {
		if v.reply != "" || v.conversation != resourceID(project, source, "conversation", "", key) {
			return v, conflict()
		}
	} else if v.reply != resourceID(project, source, "message", "", item.ReplyToSourceKey) {
		return v, conflict()
	}
	return v, nil
}
