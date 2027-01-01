package projectmap

import (
	"context"
	"database/sql"
	"errors"

)

func insertImportFirstCapture(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, project, source string, m ImportMapping) error {
	// Only the first verified capture creates this independent witness.
	// A prior row at this key is inconsistent, not a replay receipt.
	result, err := q.ExecContext(ctx, `INSERT INTO project_map_import_first_captures(project_id,source_key,item_key,entry_revision,entry_id,source_revision)
 VALUES(?,?,?,?,?,?) ON CONFLICT(project_id,source_key,item_key,entry_revision) DO NOTHING`,
		project, source, m.SourceKey, m.EntryRevision, m.EntryID, m.SourceRevision)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return unavailable()
	}
	return nil
}

func readImportFirstCapture(ctx context.Context, q importIdentityReader, project, source string, m ImportMapping) (ImportMapping, error) {
	first := m
	var entry sql.NullString
	var sourceRev sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN typeof(entry_id)='text' AND octet_length(entry_id)<=128 THEN entry_id END,`+importSourceRevisionProjection+`
 FROM project_map_import_first_captures WHERE project_id=? AND source_key=? AND item_key=? AND entry_revision=?`,
		project, source, m.SourceKey, m.EntryRevision).Scan(&entry, &sourceRev)
	if errors.Is(err, sql.ErrNoRows) {
		return ImportMapping{}, unavailable()
	}
	if err != nil {
		return ImportMapping{}, err
	}
	if !entry.Valid || entry.String != m.EntryID || !sourceRev.Valid || sourceRev.Int64 < 2 || sourceRev.Int64 > m.SourceRevision {
		return ImportMapping{}, unavailable()
	}
	first.EntryID, first.SourceRevision = entry.String, sourceRev.Int64
	return first, nil
}

func insertImportInitialCapture(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, project, source string, m ImportMapping) error {
	result, err := q.ExecContext(ctx, `INSERT INTO project_map_import_initial_captures(project_id,source_key,item_key,entry_id,entry_revision,source_revision)
 VALUES(?,?,?,?,?,?) ON CONFLICT(project_id,source_key,item_key) DO NOTHING`,
		project, source, m.SourceKey, m.EntryID, m.EntryRevision, m.SourceRevision)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return unavailable()
	}
	return nil
}

const importInitialCaptureColumns = `CASE WHEN typeof(entry_id)='text' AND octet_length(entry_id)<=128 THEN entry_id END,` + importApprovalRevisionsProjection

func readImportInitialCapture(ctx context.Context, q importIdentityReader, project, source, item string) (ImportMapping, bool, error) {
	return decodeImportInitialCapture(item, q.QueryRowContext(ctx, `SELECT `+importInitialCaptureColumns+`
 FROM project_map_import_initial_captures WHERE project_id=? AND source_key=? AND item_key=?`,
		project, source, item))
}

func decodeImportInitialCapture(item string, row rowScanner) (ImportMapping, bool, error) {
	m := ImportMapping{SourceKey: item}
	var entry sql.NullString
	var entryRev, sourceRev sql.NullInt64
	err := row.Scan(&entry, &entryRev, &sourceRev)
	if errors.Is(err, sql.ErrNoRows) {
		return ImportMapping{}, false, nil
	}
	if err != nil {
		return ImportMapping{}, false, err
	}
	if !entry.Valid || entry.String == "" || !entryRev.Valid || entryRev.Int64 != 1 || !sourceRev.Valid || sourceRev.Int64 < 1 {
		return ImportMapping{}, false, unavailable()
	}
	m.EntryID, m.EntryRevision, m.SourceRevision = entry.String, entryRev.Int64, sourceRev.Int64
	return m, true, nil
}
