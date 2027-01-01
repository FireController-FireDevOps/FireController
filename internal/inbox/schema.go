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

const NativeWorkerHandlingCutoverKey = "inbox:native_worker_handling_through_sequence"

// WorkerCreationSchemaVersion records explicit creation proof only for new
// worker messages. The predecessor prepared importer could write unread rows
// without a send event, so absence of that event cannot identify a lost native
// send. Predecessor rows are neither classified nor required to acquire v9 proof.
const WorkerCreationSchemaVersion = 9

const WorkerCreationCutoverKey = "inbox:worker_creation_through_message_sequence"

func workerCreationInvalid() error {
	return core.Fail("schema_invalid", "The Inbox worker creation boundary or proof is unavailable.", 500)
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

func EnsureSchema(ctx context.Context, store *core.Store) error {
	if err := store.EnsureSchema(ctx, "inbox"); err != nil {
		return err
	}
	return store.EnsureSchema(ctx, AttentionDomain)
}
