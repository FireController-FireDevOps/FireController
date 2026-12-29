package coordimport

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

const snapshotMessageMappingPageSQL = `SELECT
	CASE WHEN typeof(project_id)='text' AND length(CAST(project_id AS BLOB))<=128*` + importStorageTextScale + ` THEN project_id END,
	CASE WHEN typeof(source)='text' AND length(CAST(source AS BLOB))<=200*` + importStorageTextScale + ` THEN source END,
	CASE WHEN typeof(source_key)='text' AND length(CAST(source_key AS BLOB))<=200*` + importStorageTextScale + ` THEN source_key END,
	import_revision,
	CASE WHEN typeof(source_sha256)='text' AND length(CAST(source_sha256 AS BLOB))=64*` + importStorageTextScale + ` THEN source_sha256 END,
	CASE WHEN typeof(created_at)='text' AND length(CAST(created_at AS BLOB))<=64*` + importStorageTextScale + ` THEN created_at END
FROM coordination_import_messages
WHERE (project_id,source,source_key)>(? COLLATE BINARY,? COLLATE BINARY,? COLLATE BINARY) ORDER BY project_id COLLATE BINARY,source COLLATE BINARY,source_key COLLATE BINARY LIMIT 25`

func validateMessageMappingBudget(ctx context.Context, db SnapshotReader) error {
	// Apply the same stored-byte bound as the page projection before grouping
	// raw project keys. Keep the existing binary per-revision cardinality check.
	var oversizedKey bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM coordination_import_messages WHERE typeof(project_id)<>'text' OR length(CAST(project_id AS BLOB))>128*`+importStorageTextScale+`)`).Scan(&oversizedKey); err != nil {
		return err
	}
	if oversizedKey {
		return conflict()
	}
	var oversized bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM coordination_import_messages GROUP BY project_id COLLATE BINARY,import_revision HAVING count(*)>100)`).Scan(&oversized); err != nil {
		return err
	}
	if oversized {
		return conflict()
	}
	return nil
}

func validateMessageSnapshot(ctx context.Context, db SnapshotReader, state map[string]int64, snapshotTx *sql.Tx) error {
	var checkedInboxBoundary bool
	type ref struct {
		project, source, key, hash, at string
		revision                       int64
	}
	if err := validateMessageMappingBudget(ctx, db); err != nil {
		return err
	}
	var expectedRows int64
	if snapshotTx != nil {
		// Prove closure before selecting the local-edge path. The verified
		// project/message key makes each parent probe an indexed lookup;
		// there is no scan of an individual message's ancestry.
		var missingParent bool
		if err := snapshotTx.QueryRowContext(ctx, `SELECT count(*), COALESCE(MAX(CASE WHEN
			m.reply_message_id COLLATE BINARY<>'' AND NOT EXISTS(
				SELECT 1 FROM coordination_import_messages p
				WHERE p.project_id COLLATE BINARY=m.project_id AND p.message_id COLLATE BINARY=m.reply_message_id
				AND p.source COLLATE BINARY=m.source AND p.conversation_id COLLATE BINARY=m.conversation_id
				AND p.import_revision<=m.import_revision) THEN 1 ELSE 0 END),0)
			FROM coordination_import_messages m`).Scan(&expectedRows, &missingParent); err != nil {
			return err
		}
		if missingParent {
			return conflict()
		}
	}
	var checkedRows int64
	lastProject, lastSource, lastKey := "", "", ""
	for {
		rows, err := db.QueryContext(ctx, snapshotMessageMappingPageSQL, lastProject, lastSource, lastKey)
		if err != nil {
			return err
		}
		refs := make([]ref, 0, 25)
		for rows.Next() {
			var r ref
			if err = rows.Scan(&r.project, &r.source, &r.key, &r.revision, &r.hash, &r.at); err != nil {
				break
			}
			refs = append(refs, r)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		if len(refs) != 0 && !checkedInboxBoundary {
			// Imported message provenance requires a current, stamped Inbox.
			// Physically current-looking tables alone are not a domain stamp.
			var version string
			err := db.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='schema:inbox' AND typeof(value)='text'`).Scan(&version)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err != nil || version != strconv.Itoa(inbox.WorkerCreationSchemaVersion) {
				return conflict()
			}
			if err := inbox.ValidateCurrentPhysicalSchema(ctx, db); err != nil {
				return err
			}
			if err := inbox.ValidateWorkerCreationBoundary(ctx, db); err != nil {
				return err
			}
			checkedInboxBoundary = true
		}
		for _, r := range refs {
			at, e := time.Parse(time.RFC3339Nano, r.at)
			if len(r.project) > 128 || len(r.source) > 200 || len(r.key) > 200 || len(r.at) > 64 || state[r.project] < r.revision || r.revision < 1 || !validHash(r.hash) || e != nil || at.IsZero() {
				return conflict()
			}
			v, err := readSnapshotMessage(ctx, db, r.project, r.source, r.key, snapshotTx, inbox.WorkerCreationSchemaVersion)
			if err != nil {
				return err
			}
			var original bool
			if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM coordination_import_batches WHERE project_id COLLATE BINARY=? AND revision=? AND source COLLATE BINARY=? AND source_sha256 COLLATE BINARY=? AND created_at COLLATE BINARY=?)`, r.project, r.revision, r.source, r.hash, r.at).Scan(&original); err != nil {
				return err
			}
			if !original {
				return conflict()
			}
			// A same-source parent mapping must also be covered by this scan.
			// In a single immutable transaction every edge composes with its
			// parent's edge; strict native sequence descent proves termination
			// at a unique checked root without repeated ancestor walks.
			if v.item.ReplyToSourceKey != "" {
				var parent bool
				if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM coordination_import_messages WHERE project_id COLLATE BINARY=? AND source COLLATE BINARY=? AND source_key COLLATE BINARY=? AND message_id=? AND conversation_id=? AND import_revision<=?)`, r.project, r.source, v.item.ReplyToSourceKey, v.reply, v.conversation, r.revision).Scan(&parent); err != nil {
					return err
				}
				if !parent {
					return conflict()
				}
			}
			checkedRows++
			lastProject, lastSource, lastKey = r.project, r.source, r.key
		}
		if len(refs) < 25 {
			break
		}
	}
	if snapshotTx != nil && checkedRows != expectedRows {
		return conflict()
	}
	return ctx.Err()
}

// Prepared imports mint deterministic message_ identifiers. Each retained
// imported message must still have its exact source mapping.
func validateImportedMessageCoverage(ctx context.Context, db SnapshotReader) error {
	const query = `SELECT EXISTS(SELECT 1 FROM inbox_messages n
 WHERE n.id GLOB 'message_*' AND length(n.id)=40 AND substr(n.id,9) NOT GLOB '*[^0-9a-f]*'
 AND NOT EXISTS(SELECT 1 FROM coordination_import_messages m WHERE m.project_id COLLATE BINARY=n.project_id AND m.message_id COLLATE BINARY=n.id))`
	var missing bool
	if err := db.QueryRowContext(ctx, query).Scan(&missing); err != nil {
		return err
	}
	if missing {
		return conflict()
	}
	return ctx.Err()
}
