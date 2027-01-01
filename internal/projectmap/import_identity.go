package projectmap

import (
	"context"
	"database/sql"
	"errors"
)

const insertImportIdentity = `INSERT INTO project_map_import_identities(project_id,source_key,item_key,entry_id) VALUES(?,?,?,?)`

// SQLite measures CAST(TEXT AS BLOB) in the database encoding. Keep SQL
// projections bounded in storage, and enforce the canonical UTF-8 limits
// after decoding: valid UTF-8 can require twice as many bytes in UTF-16.
const importTextStorageScale = `(SELECT CASE encoding WHEN 'UTF-8' THEN 1 WHEN 'UTF-16le' THEN 2 WHEN 'UTF-16be' THEN 2 END FROM pragma_encoding)`

type importIdentityReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// rowScanner is a *sql.Row, or one row of a batched read (importPlanFacts).
type rowScanner interface {
	Scan(...any) error
}

const importIdentityColumns = `CASE WHEN typeof(entry_id)='text' AND octet_length(entry_id)<=?*` + importTextStorageScale + ` THEN entry_id END`

func readImportIdentity(ctx context.Context, q importIdentityReader, project, source, key string) (string, bool, error) {
	return decodeImportIdentity(q.QueryRowContext(ctx, `SELECT `+importIdentityColumns+`
 FROM project_map_import_identities WHERE project_id=? AND source_key=? AND item_key=?`, len("map_entry_")+32, project, source, key))
}

func decodeImportIdentity(row rowScanner) (string, bool, error) {
	var id sql.NullString
	err := row.Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !id.Valid || !entryID.MatchString(id.String) {
		return "", false, unavailable()
	}
	return id.String, true, nil
}

const insertImportMembership = `INSERT INTO project_map_import_membership(project_id,source_key,item_key,entry_id,source_revision) VALUES(?,?,?,?,?)`

const importMembershipColumns = `CASE WHEN typeof(entry_id)='text' AND octet_length(entry_id)<=?*` + importTextStorageScale + ` THEN entry_id END,
 CASE WHEN typeof(source_revision)='integer' AND source_revision>=1 THEN source_revision END`

func readImportMembership(ctx context.Context, q importIdentityReader, project, source, key string) (string, int64, bool, error) {
	return decodeImportMembership(q.QueryRowContext(ctx, `SELECT `+importMembershipColumns+` FROM project_map_import_membership WHERE project_id=? AND source_key=? AND item_key=?`, len("map_entry_")+32, project, source, key))
}

func decodeImportMembership(row rowScanner) (string, int64, bool, error) {
	var id sql.NullString
	var revision sql.NullInt64
	err := row.Scan(&id, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	if !id.Valid || !entryID.MatchString(id.String) || !revision.Valid {
		return "", 0, false, unavailable()
	}
	return id.String, revision.Int64, true, nil
}
