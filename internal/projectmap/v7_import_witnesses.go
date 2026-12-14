package projectmap

import (
	"context"
	"database/sql"
)

// BuildInstalledV7ImportWitnesses derives the new witnesses from the exact
// retained import history. The caller owns the one v7 startup transaction and
// validates the complete current snapshot after the witnesses are present.
func BuildInstalledV7ImportWitnesses(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,source_key,revision,actor_id,worker_id,created_at,
 CASE WHEN typeof(record_json)='text' AND octet_length(record_json)<=?*`+importTextStorageScale+` THEN record_json END
 FROM project_map_import_history ORDER BY project_id,source_key,revision`, MaxImportRecordBytes)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var project, source, actor, worker, at string
		var revision int64
		var raw sql.NullString
		if err := rows.Scan(&project, &source, &revision, &actor, &worker, &at, &raw); err != nil {
			return err
		}
		if !raw.Valid {
			return unavailable()
		}
		record, err := decodeImportRecord(raw.String)
		if err != nil {
			return err
		}
		if record.SourceKey != source || record.Revision != revision || record.ActorID != actor ||
			record.WorkerID != worker || record.CreatedAt != at {
			return unavailable()
		}
		if err := insertImportSourceProof(ctx, tx, project, source, revision, importSourceProof(raw.String, actor, worker, at)); err != nil {
			return err
		}
		for _, mapping := range record.Mappings {
			if err := buildV7ImportCapture(ctx, tx, project, source, revision, mapping); err != nil {
				return err
			}
		}
	}
	return rows.Err()
}

func buildV7ImportCapture(ctx context.Context, tx *sql.Tx, project, source string, revision int64, mapping ImportMapping) error {
	previous, found, err := readImportApprovalHistoryBefore(ctx, tx, project, source, mapping.SourceKey, revision)
	if err != nil {
		return err
	}
	if !found {
		if err := insertImportInitialCapture(ctx, tx, project, source, mapping); err != nil {
			return err
		}
	}
	if mapping.EntryRevision > 1 && (!found || previous.EntryRevision != mapping.EntryRevision) {
		if err := insertImportFirstCapture(ctx, tx, project, source, mapping); err != nil {
			return err
		}
	}
	return advanceImportLatestOccurrence(ctx, tx, project, source, mapping.SourceKey, previous.SourceRevision, mapping.SourceRevision)
}
