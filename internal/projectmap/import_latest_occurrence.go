package projectmap

import (
	"context"
	"database/sql"
	"errors"
)

const importLatestOccurrenceColumns = `CASE WHEN typeof(source_revision)='integer' AND source_revision>=1 THEN source_revision END`

func readImportLatestOccurrence(ctx context.Context, q importIdentityReader, project, source, item string) (int64, bool, error) {
	return decodeImportLatestOccurrence(q.QueryRowContext(ctx, `SELECT `+importLatestOccurrenceColumns+`
 FROM project_map_import_latest_occurrences WHERE project_id=? AND source_key=? AND item_key=?`, project, source, item))
}

func decodeImportLatestOccurrence(row rowScanner) (int64, bool, error) {
	var revision sql.NullInt64
	err := row.Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !revision.Valid {
		return 0, false, unavailable()
	}
	return revision.Int64, true, nil
}

// The new owning history row must already exist in the same transaction.
// A fresh key must not already have a witness; existing keys advance only from
// the exact prior source revision proved by the planner or canonical seed.
func advanceImportLatestOccurrence(ctx context.Context, q importApprovalWriter, project, source, item string, prior, next int64) error {
	if prior < 0 || next <= prior {
		return unavailable()
	}
	var result sql.Result
	var err error
	if prior == 0 {
		result, err = q.ExecContext(ctx, `INSERT INTO project_map_import_latest_occurrences
 (project_id,source_key,item_key,source_revision) VALUES(?,?,?,?)
 ON CONFLICT(project_id,source_key,item_key) DO NOTHING`, project, source, item, next)
	} else {
		result, err = q.ExecContext(ctx, `UPDATE project_map_import_latest_occurrences SET source_revision=?
 WHERE project_id=? AND source_key=? AND item_key=? AND source_revision=?`, next, project, source, item, prior)
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return unavailable()
	}
	return nil
}
