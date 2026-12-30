package projectmap

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func decodeImportRecord(raw string) (ImportRecord, error) {
	var record ImportRecord
	if len(raw) > MaxImportRecordBytes || strictjson.Decode([]byte(raw), &record) != nil || record.Revision < 1 || !importKey.MatchString(record.SourceKey) || record.SourceKey != record.Document.Source.Key || !validID(record.ActorID) || !validID(record.WorkerID) || !validStamp(record.CreatedAt) {
		return record, unavailable()
	}
	normalized, err := NormalizeImportDocument(record.Document)
	if err != nil || !sameImportDocument(normalized, record.Document) || len(record.Mappings) != len(record.Document.Entries) {
		return record, unavailable()
	}
	seen := map[string]bool{}
	for n, m := range record.Mappings {
		if m.SourceKey != record.Document.Entries[n].SourceKey || !entryID.MatchString(m.EntryID) || seen[m.EntryID] || m.EntryRevision < 1 || m.SourceRevision != record.Revision {
			return record, unavailable()
		}
		seen[m.EntryID] = true
	}
	canonical, err := json.Marshal(record)
	if err != nil || string(canonical) != raw {
		return record, unavailable()
	}
	return record, nil
}

// importRecordRow projects the bounded raw columns before Go receives JSON. The
// source's pointer and its latest history record must agree.
func importRecordRow(ctx context.Context, tx importIdentityReader, project, source string) *sql.Row {
	return tx.QueryRowContext(ctx, `SELECT s.revision,CASE WHEN length(CAST(s.record_json AS BLOB))<=? AND s.record_json=h.record_json AND NOT EXISTS (SELECT 1 FROM project_map_import_history newer WHERE newer.project_id=s.project_id AND newer.source_key=s.source_key AND newer.revision>s.revision) THEN s.record_json ELSE NULL END,h.actor_id,h.worker_id,h.created_at FROM project_map_import_sources s LEFT JOIN project_map_import_history h ON h.project_id=s.project_id AND h.source_key=s.source_key AND h.revision=s.revision WHERE s.project_id=? AND s.source_key=?`, MaxImportRecordBytes, project, source)
}

func readImportRecord(ctx context.Context, tx importIdentityReader, project, source string) (ImportRecord, error) {
	var raw sql.NullString
	var rowRevision int64
	var actor, worker, at sql.NullString
	err := importRecordRow(ctx, tx, project, source).Scan(&rowRevision, &raw, &actor, &worker, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return ImportRecord{}, unavailable()
	}
	if err != nil {
		return ImportRecord{}, err
	}
	if !raw.Valid || !actor.Valid || !worker.Valid || !at.Valid {
		return ImportRecord{}, unavailable()
	}
	record, err := decodeImportRecord(raw.String)
	if err != nil {
		return ImportRecord{}, err
	}
	if record.SourceKey != source || record.Revision != rowRevision || record.ActorID != actor.String || record.WorkerID != worker.String || record.CreatedAt != at.String {
		return ImportRecord{}, unavailable()
	}
	return record, nil
}
