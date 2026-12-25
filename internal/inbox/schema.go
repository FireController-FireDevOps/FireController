package inbox

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const rootCountIndexSQL = `CREATE INDEX inbox_conversation_roots ON inbox_messages(project_id,conversation_id) WHERE reply_to_message_id IS NULL`

func validateMessageTable(ctx context.Context, q queryer) error {
	var ddl sql.NullString
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(sql AS BLOB))<=16384 THEN sql END
		FROM sqlite_schema WHERE type='table' AND name='inbox_messages'`).Scan(&ddl)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return normalizeInboxSchemaReadError(err)
	}
	expected := inboxMessageTableSQL
	var asciiBytes int
	if err := q.QueryRowContext(ctx, "SELECT octet_length('a')").Scan(&asciiBytes); err != nil {
		return normalizeInboxSchemaReadError(err)
	}
	if asciiBytes == 2 {
		expected = utf16MessageTableSQL(expected)
	}
	if !ddl.Valid || !matchInboxDDL(ddl.String, expected) {
		return core.Fail("schema_invalid", "Inbox message table is unavailable.", 500)
	}
	var restricted bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM pragma_index_list('inbox_messages') WHERE origin='c' AND "unique"=1
	)`).Scan(&restricted)
	if err != nil {
		return normalizeInboxSchemaReadError(err)
	}
	if restricted {
		return core.Fail("schema_invalid", "Inbox message table is unavailable.", 500)
	}
	return nil
}

// The conversation writer inserts the root message after its conversation in
// the same transaction. The current layout must defer that foreign key.
func validateConversationTable(ctx context.Context, q queryer) error {
	var ddl sql.NullString
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(sql AS BLOB))<=16384 THEN sql END
		FROM sqlite_schema WHERE type='table' AND name='inbox_conversations'`).Scan(&ddl)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return normalizeInboxSchemaReadError(err)
	}
	if !ddl.Valid || inboxDefinition(ddl.String) != inboxDefinition(inboxConversationTableSQL) {
		return core.Fail("schema_invalid", "Inbox conversation table is unavailable.", 500)
	}
	return nil
}

// Receipt writes rely on the stored state and revision constraints.
func validateRecipientStateTable(ctx context.Context, q queryer) error {
	var ddl sql.NullString
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(sql AS BLOB))<=16384 THEN sql END
    FROM sqlite_schema WHERE type='table' AND name='inbox_recipient_state'`).Scan(&ddl)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return normalizeInboxSchemaReadError(err)
	}
	if !ddl.Valid || inboxDefinition(ddl.String) != inboxDefinition(inboxRecipientStateTableSQL) {
		return core.Fail("schema_invalid", "Inbox recipient state table is unavailable.", 500)
	}
	return nil
}

const recipientWorkerPageIndexSQL = `CREATE INDEX inbox_recipient_worker_page ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE origin_kind='worker'`
const senderPageIndexSQL = `CREATE INDEX inbox_sender_page ON inbox_messages(project_id,sender_worker_id,sequence)`

const (
	recipientUnreadWhere     = "outbox_state<2"
	recipientPendingWhere    = "outbox_state<3"
	recipientWorkerOnlyWhere = "origin_kind='worker'"
)

const (
	outboxUnreadWhere            = "origin_kind='worker' AND outbox_state<2"
	outboxUnacknowledgedWhere    = "origin_kind='worker' AND outbox_state<3"
	outboxUnreadIndexSQL         = "CREATE INDEX inbox_sender_unread_page ON inbox_messages(project_id,sender_worker_id,sequence) WHERE " + outboxUnreadWhere
	outboxUnacknowledgedIndexSQL = "CREATE INDEX inbox_sender_unacknowledged_page ON inbox_messages(project_id,sender_worker_id,sequence) WHERE " + outboxUnacknowledgedWhere
	outboxRefreshNew             = "UPDATE inbox_messages SET outbox_state=CASE WHEN NEW.acknowledged=1 THEN 3 WHEN NEW.seen=1 THEN 2 ELSE 1 END WHERE project_id=NEW.project_id AND id=NEW.message_id AND recipient_worker_id=NEW.worker_id;"
	outboxClearOld               = "UPDATE inbox_messages SET outbox_state=0 WHERE project_id=OLD.project_id AND id=OLD.message_id AND recipient_worker_id=OLD.worker_id"
	outboxInsertTriggerSQL       = "CREATE TRIGGER inbox_outbox_receipt_insert AFTER INSERT ON inbox_recipient_state BEGIN " + outboxRefreshNew + " END"
	outboxUpdateTriggerSQL       = "CREATE TRIGGER inbox_outbox_receipt_update AFTER UPDATE OF project_id,message_id,worker_id,seen,acknowledged ON inbox_recipient_state BEGIN " + outboxClearOld + " AND (OLD.project_id<>NEW.project_id OR OLD.message_id<>NEW.message_id OR OLD.worker_id<>NEW.worker_id); " + outboxRefreshNew + " END"
	outboxDeleteTriggerSQL       = "CREATE TRIGGER inbox_outbox_receipt_delete AFTER DELETE ON inbox_recipient_state BEGIN " + outboxClearOld + "; END"
	outboxExpectedFromReceipt    = "COALESCE((SELECT CASE WHEN s.acknowledged=1 THEN 3 WHEN s.seen=1 THEN 2 ELSE 1 END FROM inbox_recipient_state s WHERE s.project_id=m.project_id AND s.message_id=m.id AND s.worker_id=m.recipient_worker_id),0)"
)

// OutboxProjectionTriggerSQL returns a fresh map of canonical v4 definitions for
// independent backup inventory validation.
func OutboxProjectionTriggerSQL() map[string]string {
	return map[string]string{
		"inbox_outbox_receipt_insert": outboxInsertTriggerSQL,
		"inbox_outbox_receipt_update": outboxUpdateTriggerSQL,
		"inbox_outbox_receipt_delete": outboxDeleteTriggerSQL,
	}
}

// SchemaSQL returns the current Inbox definitions for schema fixtures.
func SchemaSQL() []string {
	statements := make([]string, 0, len(currentInboxSchema))
	for _, object := range currentInboxSchema {
		statements = append(statements, object.SQL)
	}
	return statements
}

const NativeWorkerHandlingCutoverKey = "inbox:native_worker_handling_through_sequence"

// ValidateCurrentPhysicalSchema checks the physical Inbox objects required by
// current readers and writes before a current-schema restore can be activated.
func ValidateCurrentPhysicalSchema(ctx context.Context, q queryer) error {
	if count, err := countInboxReservedObjects(ctx, q); err != nil {
		return err
	} else if count != len(currentInboxSchema) {
		return core.Fail("schema_invalid", "The Inbox schema does not have exactly one object per reserved name.", 500)
	}
	if err := validateConversationTable(ctx, q); err != nil {
		return err
	}
	if err := validateMessageTable(ctx, q); err != nil {
		return err
	}
	if err := validateRecipientStateTable(ctx, q); err != nil {
		return err
	}
	if err := validateCurrentInboxBase(ctx, q); err != nil {
		return err
	}
	for _, object := range currentInboxSchema {
		if object.Type == "table" && object.Name != "inbox_contact_notices" {
			continue
		}
		if err := validateInboxSchemaObject(ctx, q, object); err != nil {
			return err
		}
	}
	return validateWorkerCreationTable(ctx, q)
}

// Current writers rely on the declared keys for receipt and conversation
// uniqueness and on both base pagination indexes. Validate the same final
// shape at startup and backup admission; never repair a predecessor layout here.
func validateCurrentInboxBase(ctx context.Context, q queryer) error {
	// Named receipt triggers are validated separately. No additional schema
	// programs may run on writes to the current Inbox's base tables.
	var unexpectedTrigger bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema
		WHERE type='trigger' AND tbl_name COLLATE NOCASE IN ('inbox_messages','inbox_conversations','inbox_recipient_state')
		AND NOT (tbl_name='inbox_recipient_state' AND name IN
			('inbox_outbox_receipt_insert','inbox_outbox_receipt_update','inbox_outbox_receipt_delete')))`).Scan(&unexpectedTrigger); err != nil {
		return normalizeInboxSchemaReadError(err)
	}
	if unexpectedTrigger {
		return core.Fail("schema_invalid", "An Inbox base table has an unsupported trigger.", 500)
	}
	if err := validateCurrentInboxIndexKinds(ctx, q); err != nil {
		return err
	}
	var restrictedReceipt, restrictedConversation bool
	if err := q.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM pragma_index_list('inbox_recipient_state') WHERE origin='c' AND "unique"=1),
		EXISTS(SELECT 1 FROM pragma_index_list('inbox_conversations') WHERE origin='c' AND "unique"=1)
	`).Scan(&restrictedReceipt, &restrictedConversation); err != nil {
		return normalizeInboxSchemaReadError(err)
	}
	if restrictedReceipt {
		return core.Fail("schema_invalid", "Inbox recipient state table has unsupported uniqueness.", 500)
	}
	if restrictedConversation {
		return core.Fail("schema_invalid", "Inbox conversations table has unsupported uniqueness.", 500)
	}
	return nil
}

// SQLite evaluates index expressions and partial predicates on writes. Base
// Inbox tables may keep plain nonunique lookups; only the authored message
// partial indexes (whose exact DDL is checked separately) may filter rows.
func validateCurrentInboxIndexKinds(ctx context.Context, q queryer) error {
	var partialNames []any
	for _, object := range currentInboxSchema {
		if object.Type == "index" && strings.Contains(object.SQL, " WHERE ") {
			partialNames = append(partialNames, object.Name)
		}
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(partialNames)), ",")
	var restricted bool
	err := q.QueryRowContext(ctx, `WITH base_tables(name) AS (
		VALUES ('inbox_messages'), ('inbox_conversations'), ('inbox_recipient_state')
	)
	SELECT EXISTS(
		SELECT 1 FROM base_tables AS t, pragma_index_list(t.name) AS i
		WHERE (i.partial=1 AND (t.name<>'inbox_messages' OR i.name NOT IN (`+placeholders+`)))
		OR EXISTS (
			SELECT 1 FROM pragma_index_xinfo(i.name) AS k WHERE k."key"=1 AND k.cid<0
		)
	)`, partialNames...).Scan(&restricted)
	if err != nil {
		return normalizeInboxSchemaReadError(err)
	}
	if restricted {
		return core.Fail("schema_invalid", "An Inbox base table has an unsupported computed or partial index.", 500)
	}
	return nil
}

func validateInboxSchemaObject(ctx context.Context, q queryer, object core.SchemaObject) error {
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(sql AS BLOB))<=16384 THEN sql END
FROM sqlite_schema WHERE name=? AND type=? AND tbl_name=?`, object.Name, object.Type, object.Table).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return normalizeInboxSchemaReadError(err)
	}
	if !raw.Valid || !matchInboxDDL(raw.String, object.SQL) {
		return core.Fail("schema_invalid", "A required Inbox schema object is unavailable.", 500)
	}
	return nil
}

// WorkerCreationSchemaVersion records explicit creation proof only for new
// worker messages. The predecessor prepared importer could write unread rows
// without a send event, so absence of that event cannot identify a lost native
// send. Predecessor rows are neither classified nor required to acquire v9 proof.
const WorkerCreationSchemaVersion = 9

const WorkerCreationCutoverKey = "inbox:worker_creation_through_message_sequence"

const workerCreationTableSQL = `CREATE TABLE inbox_worker_creation (
 message_sequence INTEGER PRIMARY KEY REFERENCES inbox_messages(sequence),
 sent_sequence INTEGER NOT NULL CHECK(typeof(sent_sequence)='integer' AND sent_sequence>=0)
)`

func workerCreationInvalid() error {
	return core.Fail("schema_invalid", "The Inbox worker creation boundary or proof is unavailable.", 500)
}

func validateWorkerCreationTable(ctx context.Context, q queryer) error {
	var ddl sql.NullString
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(sql AS BLOB))<=16384 THEN sql END FROM sqlite_schema
	 WHERE type='table' AND name='inbox_worker_creation'`).Scan(&ddl)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return normalizeInboxSchemaReadError(err)
	}
	if !ddl.Valid || inboxDefinition(ddl.String) != workerCreationTableSQL {
		return workerCreationInvalid()
	}
	// Accept plain lookup indexes. Ignore the implicit rowid stored as an
	// auxiliary column, but do not admit expression keys or partial indexes.
	// The creation proof table has no authored trigger programs.
	var restricted bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM pragma_index_list('inbox_worker_creation') AS i
		WHERE i."unique"=1 OR i.partial=1 OR EXISTS (
			SELECT 1 FROM pragma_index_xinfo(i.name) AS k WHERE k."key"=1 AND k.cid<0
		)
	) OR EXISTS (
		SELECT 1 FROM sqlite_schema
		WHERE type='trigger' AND tbl_name='inbox_worker_creation' COLLATE NOCASE
	)`).Scan(&restricted)
	if err != nil {
		return normalizeInboxSchemaReadError(err)
	}
	if restricted {
		return workerCreationInvalid()
	}
	return nil
}

// Count reserved names case-insensitively across object types, as the
// installer does. The separately validated exact declarations require each
// reserved name to be present, so the total also detects extra matches.
func countInboxReservedObjects(ctx context.Context, q queryer) (int, error) {
	names := make([]any, 0, len(currentInboxSchema))
	for _, object := range currentInboxSchema {
		names = append(names, object.Name)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")
	var count int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name COLLATE NOCASE IN ("+placeholders+")", names...).Scan(&count)
	if err != nil {
		return 0, normalizeInboxSchemaReadError(err)
	}
	return count, nil
}

// ValidateUninstalledSchema rejects reserved Inbox objects or witnesses without
// their schema domain. The first install reserves these same authored names.
func ValidateUninstalledSchema(ctx context.Context, q queryer) error {
	if count, err := countInboxReservedObjects(ctx, q); err != nil {
		return err
	} else if count != 0 {
		return core.Fail("schema_invalid", "An unstamped inbox schema already has storage objects.", 500)
	}
	var occupied bool
	err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM metadata WHERE key IN (?,?))",
		WorkerCreationCutoverKey, NativeWorkerHandlingCutoverKey).Scan(&occupied)
	if err != nil {
		return normalizeInboxSchemaReadError(err)
	}
	if occupied {
		return workerCreationInvalid()
	}
	return validateUninstalledMessageAllocator(ctx, q)
}

// The core events table supplies sqlite_sequence even before Inbox has been
// installed. A clean Inbox first install has no allocator row of its own.
func validateUninstalledMessageAllocator(ctx context.Context, q queryer) error {
	var occupied bool
	err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_sequence WHERE name='inbox_messages')").Scan(&occupied)
	if err != nil {
		return normalizeInboxSchemaReadError(err)
	}
	if occupied {
		return workerCreationInvalid()
	}
	return nil
}

// Limit the allocator scan to two rows, and use the INTEGER PRIMARY KEY to
// find the largest retained message sequence without scanning messages.
func inboxMessageHighWater(ctx context.Context, q queryer) (int64, error) {
	var allocators, valid, highest, retained int64
	err := q.QueryRowContext(ctx, `SELECT count(*), count(CASE WHEN typeof(seq)='integer' AND seq>=0 THEN seq END),
	 COALESCE(MAX(CASE WHEN typeof(seq)='integer' AND seq>=0 THEN seq END),0),
	 (SELECT COALESCE(MAX(sequence),0) FROM inbox_messages)
	 FROM (SELECT seq FROM sqlite_sequence WHERE name='inbox_messages' LIMIT 2)`).Scan(&allocators, &valid, &highest, &retained)
	if err != nil {
		return 0, err
	}
	if allocators > 1 || allocators != valid || retained < 0 || highest < retained || highest == math.MaxInt64 {
		return 0, workerCreationInvalid()
	}
	return highest, nil
}

// ValidateWorkerCreationBoundary verifies the v9 boundary before activation,
// or the exact allocator that Inbox 2 through 8 retains across the upgrade.
func ValidateWorkerCreationBoundary(ctx context.Context, q queryer) error {
	_, err := readWorkerCreationCutover(ctx, q)
	return err
}

// A canonical nonnegative int64 fence uses at most 19 decimal digits. The
// physical reads below allow up to 38 bytes for UTF-16, then check canonical text.
func readWorkerCreationCutover(ctx context.Context, q queryer) (int64, error) {
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN typeof(value)='text' AND length(CAST(value AS BLOB)) BETWEEN 1 AND 38
	 THEN value END FROM metadata WHERE key=?`, WorkerCreationCutoverKey).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	boundary, err := strconv.ParseInt(raw.String, 10, 64)
	if err != nil || !raw.Valid || boundary < 0 || strconv.FormatInt(boundary, 10) != raw.String {
		return 0, workerCreationInvalid()
	}
	highWater, err := inboxMessageHighWater(ctx, q)
	if err != nil {
		return 0, err
	}
	if boundary > highWater {
		return 0, workerCreationInvalid()
	}
	return boundary, nil
}

func inboxCutoverInvalid() error {
	return core.Fail("schema_invalid", "The Inbox native handling event boundary is unavailable.", 500)
}

// The events AUTOINCREMENT allocator can be ahead of retained rows after an
// unrelated history prune. The two-row lookahead detects duplicate allocator
// records; the positive INTEGER high-water must cover the retained maximum
// without walking the events table.
func inboxEventHighWater(ctx context.Context, q queryer) (int64, error) {
	var allocators, highest, retained int64
	if err := q.QueryRowContext(ctx, `SELECT count(*),
	COALESCE(MAX(CASE WHEN typeof(seq)='integer' AND seq>0 THEN seq ELSE -1 END),0),
	(SELECT COALESCE(MAX(sequence),0) FROM events)
	FROM (SELECT seq FROM sqlite_sequence WHERE name='events' LIMIT 2)`).Scan(&allocators, &highest, &retained); err != nil {
		return 0, err
	}
	if allocators > 1 || highest < 0 || retained < 0 || highest < retained || highest == math.MaxInt64 {
		return 0, inboxCutoverInvalid()
	}
	return highest, nil
}

// ValidateNativeWorkerHandlingBoundary shares startup's exact event fence
// admission with backup activation, without rewriting any retained records.
func ValidateNativeWorkerHandlingBoundary(ctx context.Context, q queryer) error {
	_, err := readNativeWorkerHandlingCutover(ctx, q)
	return err
}

func readNativeWorkerHandlingCutover(ctx context.Context, q queryer) (int64, error) {
	var raw sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT CASE WHEN typeof(value)='text' AND length(CAST(value AS BLOB)) BETWEEN 1 AND 38
		THEN value END FROM metadata WHERE key=?`, NativeWorkerHandlingCutoverKey).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, inboxCutoverInvalid()
		}
		return 0, err
	}
	boundary, err := strconv.ParseInt(raw.String, 10, 64)
	if err != nil || !raw.Valid || boundary < 0 || strconv.FormatInt(boundary, 10) != raw.String {
		return 0, inboxCutoverInvalid()
	}
	highWater, err := inboxEventHighWater(ctx, q)
	if err != nil {
		return 0, err
	}
	if boundary > highWater {
		return 0, inboxCutoverInvalid()
	}
	return boundary, nil
}

// The wire cap is still 16 KiB of UTF-8. Valid text can occupy twice
// that many database bytes in either UTF-16 encoding.
func utf16MessageTableSQL(ddl string) string {
	return strings.Replace(ddl, "BETWEEN 1 AND 16384", "BETWEEN 1 AND 32768", 1)
}

const inboxConversationTableSQL = `CREATE TABLE inbox_conversations (
 project_id TEXT NOT NULL REFERENCES projects(id),
 id TEXT NOT NULL,
 root_message_id TEXT NOT NULL,
 PRIMARY KEY(project_id,id),
 FOREIGN KEY(project_id,root_message_id) REFERENCES inbox_messages(project_id,id) DEFERRABLE INITIALLY DEFERRED
)`

const inboxMessageTableSQL = `CREATE TABLE "inbox_messages" (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 project_id TEXT NOT NULL REFERENCES projects(id),
 id TEXT NOT NULL,
 conversation_id TEXT NOT NULL,
 sender_worker_id TEXT,
 origin_kind TEXT NOT NULL DEFAULT 'worker' CHECK((origin_kind='worker' AND sender_worker_id IS NOT NULL) OR (origin_kind='controller' AND sender_worker_id IS NULL AND reply_to_message_id IS NULL)),
 recipient_worker_id TEXT NOT NULL,
 reply_to_message_id TEXT,
 body TEXT NOT NULL CHECK(length(CAST(body AS BLOB)) BETWEEN 1 AND 16384),
 created_at TEXT NOT NULL, outbox_state INTEGER NOT NULL DEFAULT 0 CHECK(outbox_state BETWEEN 0 AND 3),
 kind TEXT NOT NULL DEFAULT 'report',
 question_state TEXT NOT NULL DEFAULT '',
 close_reason TEXT NOT NULL DEFAULT '' CHECK(
  (kind='report' AND question_state='' AND close_reason='') OR
  (kind='question' AND origin_kind='worker' AND (
   (question_state IN ('open','answered') AND close_reason='') OR
   (question_state='closed' AND length(CAST(close_reason AS BLOB)) BETWEEN 1 AND 512 AND trim(close_reason)<>'')
  ))
 ),
 UNIQUE(project_id,id),
 FOREIGN KEY(project_id,conversation_id) REFERENCES inbox_conversations(project_id,id),
 FOREIGN KEY(project_id,sender_worker_id) REFERENCES workers(project_id,id),
 FOREIGN KEY(project_id,recipient_worker_id) REFERENCES workers(project_id,id),
 FOREIGN KEY(project_id,reply_to_message_id) REFERENCES inbox_messages(project_id,id)
)`

const inboxRecipientStateTableSQL = `CREATE TABLE inbox_recipient_state (
 project_id TEXT NOT NULL,
 message_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 seen INTEGER NOT NULL DEFAULT 0 CHECK(seen IN (0,1)),
 acknowledged INTEGER NOT NULL DEFAULT 0 CHECK(acknowledged IN (0,1) AND acknowledged <= seen),
 revision INTEGER NOT NULL DEFAULT 1 CHECK(revision >= 1),
 PRIMARY KEY(project_id,message_id,worker_id),
 FOREIGN KEY(project_id,message_id) REFERENCES inbox_messages(project_id,id),
 FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id)
)`

var currentInboxSchema = []core.SchemaObject{
	{Type: "table", Name: "inbox_conversations", Table: "inbox_conversations", SQL: inboxConversationTableSQL},
	{Type: "table", Name: "inbox_messages", Table: "inbox_messages", SQL: inboxMessageTableSQL},
	{Type: "table", Name: "inbox_recipient_state", Table: "inbox_recipient_state", SQL: inboxRecipientStateTableSQL},
	{Type: "table", Name: "inbox_worker_creation", Table: "inbox_worker_creation", SQL: workerCreationTableSQL},
	{Type: "index", Name: "inbox_recipient_page", Table: "inbox_messages", SQL: `CREATE INDEX inbox_recipient_page ON inbox_messages(project_id,recipient_worker_id,sequence)`},
	{Type: "index", Name: "inbox_conversation_page", Table: "inbox_messages", SQL: `CREATE INDEX inbox_conversation_page ON inbox_messages(project_id,conversation_id,sequence)`},
	{Type: "index", Name: "inbox_sender_page", Table: "inbox_messages", SQL: senderPageIndexSQL},
	{Type: "index", Name: "inbox_sender_unread_page", Table: "inbox_messages", SQL: outboxUnreadIndexSQL},
	{Type: "index", Name: "inbox_sender_unacknowledged_page", Table: "inbox_messages", SQL: outboxUnacknowledgedIndexSQL},
	{Type: "index", Name: "inbox_conversation_roots", Table: "inbox_messages", SQL: rootCountIndexSQL},
	{Type: "index", Name: "inbox_recipient_worker_page", Table: "inbox_messages", SQL: recipientWorkerPageIndexSQL},
	{Type: "index", Name: "inbox_recipient_unread_page", Table: "inbox_messages", SQL: "CREATE INDEX inbox_recipient_unread_page ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE " + recipientUnreadWhere},
	{Type: "index", Name: "inbox_recipient_pending_page", Table: "inbox_messages", SQL: "CREATE INDEX inbox_recipient_pending_page ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE " + recipientPendingWhere},
	{Type: "index", Name: "inbox_recipient_worker_unread_page", Table: "inbox_messages", SQL: "CREATE INDEX inbox_recipient_worker_unread_page ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE " + recipientUnreadWhere + " AND " + recipientWorkerOnlyWhere},
	{Type: "index", Name: "inbox_recipient_worker_pending_page", Table: "inbox_messages", SQL: "CREATE INDEX inbox_recipient_worker_pending_page ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE " + recipientPendingWhere + " AND " + recipientWorkerOnlyWhere},
	{Type: "trigger", Name: "inbox_outbox_receipt_insert", Table: "inbox_recipient_state", SQL: outboxInsertTriggerSQL},
	{Type: "trigger", Name: "inbox_outbox_receipt_update", Table: "inbox_recipient_state", SQL: outboxUpdateTriggerSQL},
	{Type: "trigger", Name: "inbox_outbox_receipt_delete", Table: "inbox_recipient_state", SQL: outboxDeleteTriggerSQL},
	{Type: "table", Name: "inbox_contact_notices", Table: "inbox_contact_notices", SQL: `CREATE TABLE inbox_contact_notices (
 project_id TEXT NOT NULL,
 message_id TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('branch_red','queued_merge')),
 branch TEXT NOT NULL CHECK(length(CAST(branch AS BLOB)) BETWEEN 1 AND 200),
 pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 0 AND 2147483647),
 checks TEXT NOT NULL CHECK(length(CAST(checks AS BLOB))<=420),
 quiet INTEGER NOT NULL CHECK(quiet IN (0,1)),
 inactive INTEGER NOT NULL DEFAULT 0 CHECK(inactive IN (0,1)),
 PRIMARY KEY(project_id,message_id),
 FOREIGN KEY(project_id,message_id) REFERENCES inbox_messages(project_id,id) ON DELETE CASCADE,
 CHECK((kind='branch_red' AND pull_number=0) OR (kind='queued_merge' AND pull_number>0 AND checks='' AND inactive=0))
 )`},
	{Type: "index", Name: "inbox_contact_active_branch", Table: "inbox_contact_notices", SQL: `CREATE INDEX inbox_contact_active_branch ON inbox_contact_notices(project_id,branch) WHERE kind='branch_red' AND inactive=0`},
	{Type: "index", Name: "inbox_wake_pending", Table: "inbox_messages", SQL: `CREATE INDEX inbox_wake_pending ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE outbox_state IN (1,2)`},
}

func EnsureSchema(ctx context.Context, store *core.Store) error {
	var asciiBytes int
	if err := store.DB().QueryRowContext(ctx, "SELECT octet_length('a')").Scan(&asciiBytes); err != nil {
		return core.NormalizeStorageError(err)
	}
	objects := append([]core.SchemaObject(nil), currentInboxSchema...)
	for i := range objects {
		if asciiBytes == 2 && objects[i].Name == "inbox_messages" {
			objects[i].SQL = utf16MessageTableSQL(objects[i].SQL)
		}
	}
	if err := store.EnsureCurrentSchemaWithInstall(ctx, "inbox", WorkerCreationSchemaVersion, objects, matchInboxDDL, initializeInboxBoundaries,
		func(ctx context.Context, conn *sql.Conn) error {
			if err := ValidateCurrentPhysicalSchema(ctx, conn); err != nil {
				return err
			}
			if _, err := readNativeWorkerHandlingCutover(ctx, conn); err != nil {
				return err
			}
			if _, err := readWorkerCreationCutover(ctx, conn); err != nil {
				return err
			}
			return validateOutboxProjection(ctx, conn)
		}); err != nil {
		return err
	}
	return EnsureAttentionSchema(ctx, store)
}

func matchInboxDDL(actual, expected string) bool {
	return inboxDefinition(actual) == inboxDefinition(expected)
}

func initializeInboxBoundaries(ctx context.Context, conn *sql.Conn) error {
	// The installer has only created empty tables; it has not inserted a
	// message or otherwise taken ownership of an allocator row.
	if err := validateUninstalledMessageAllocator(ctx, conn); err != nil {
		return err
	}
	events, err := inboxEventHighWater(ctx, conn)
	if err != nil {
		return err
	}
	messages, err := inboxMessageHighWater(ctx, conn)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES (?,?),(?,?)`,
		NativeWorkerHandlingCutoverKey, strconv.FormatInt(events, 10),
		WorkerCreationCutoverKey, strconv.FormatInt(messages, 10))
	return err
}
