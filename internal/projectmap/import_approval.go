package projectmap

import (
	"context"
	"database/sql"
	"errors"
)

func readImportApproval(ctx context.Context, q importIdentityReader, project, source, key string) (ImportMapping, bool, error) {
	m := ImportMapping{SourceKey: key}
	err := q.QueryRowContext(ctx, `SELECT entry_id,entry_revision,source_revision FROM project_map_import_approvals WHERE project_id=? AND source_key=? AND item_key=?`, project, source, key).Scan(&m.EntryID, &m.EntryRevision, &m.SourceRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	if !entryID.MatchString(m.EntryID) || m.EntryRevision < 1 || m.SourceRevision < 1 {
		return m, false, unavailable()
	}
	return m, true, nil
}

func readImportApprovalHistory(ctx context.Context, q importIdentityReader, project, source, key string, revision int64) (ImportMapping, bool, error) {
	m := ImportMapping{SourceKey: key}
	err := q.QueryRowContext(ctx, `SELECT entry_id,entry_revision,source_revision FROM project_map_import_approval_history WHERE project_id=? AND source_key=? AND item_key=? AND source_revision=?`, project, source, key, revision).Scan(&m.EntryID, &m.EntryRevision, &m.SourceRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	if !entryID.MatchString(m.EntryID) || m.EntryRevision < 1 || m.SourceRevision < 1 {
		return m, false, unavailable()
	}
	return m, true, nil
}
