package core

import (
	"context"
	"database/sql"
	"encoding/binary"
)

// Keep oversized keys in SQLite while validating retained project identities.
type retainedProjectPosition struct {
	last    string
	started bool
	rowID   sql.NullInt64
}

// FireController's retained projects table is an ordinary main-database
// rowid table. Refuse layouts that cannot use the canonical bookmark.
func retainedProjectRowIDAvailable(ctx context.Context, q projectHandleReader) (bool, error) {
	var available bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM pragma_table_list WHERE schema='main' AND name='projects' COLLATE NOCASE AND type='table' AND wr=0
	) AND NOT EXISTS(
		SELECT 1 FROM pragma_table_list WHERE schema='temp' AND name='projects' COLLATE NOCASE
	) AND NOT EXISTS(
		SELECT 1 FROM pragma_table_xinfo('projects','main') WHERE name='_rowid_' COLLATE NOCASE
	)`).Scan(&available)
	return available, err
}

func (p retainedProjectPosition) seek() (string, []any) {
	const tail = " ORDER BY p.id LIMIT ?"
	switch {
	case p.rowID.Valid:
		return " FROM projects p WHERE p.id>(SELECT id FROM projects WHERE _rowid_=?)" + tail, []any{p.rowID.Int64}
	case p.started:
		return " FROM projects p WHERE p.id>?" + tail, []any{p.last}
	default:
		return " FROM projects p" + tail, nil
	}
}

func (p *retainedProjectPosition) advance(id string, rowID sql.NullInt64) {
	p.last, p.started, p.rowID = id, true, rowID
}

type retainedProjectChunkReader interface {
	projectHandleReader
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func validateRetainedUTF16ProjectIDs(ctx context.Context, q retainedProjectChunkReader, order binary.ByteOrder) (bool, error) {
	var position retainedProjectPosition
	for {
		tail, args := position.seek()
		rows, err := q.QueryContext(ctx, `SELECT CASE WHEN octet_length(p.id)<=? THEN p.id END,
			CASE WHEN octet_length(p.id)<=? THEN CAST(p.id AS BLOB) END,p._rowid_`+tail,
			append(append([]any{projectHandleChunkBytes, projectHandleChunkBytes}, args...), projectHandleIDScanBatchSize)...)
		if err != nil {
			return false, err
		}
		count, wide := 0, false
		var rowID int64
		for rows.Next() {
			var id sql.NullString
			var raw []byte
			if err := rows.Scan(&id, &raw, &rowID); err != nil {
				rows.Close()
				return false, err
			}
			if !id.Valid {
				wide = true
				break
			}
			if !validUTF16ProjectID(raw, order) {
				rows.Close()
				return false, nil
			}
			position.advance(id.String, sql.NullInt64{})
			count++
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return false, err
		}
		if wide {
			valid, err := walkWideProjectID(ctx, q, rowID, order)
			if err != nil || !valid {
				return valid, err
			}
			position.advance("", sql.NullInt64{Int64: rowID, Valid: true})
		} else if count < projectHandleIDScanBatchSize {
			return true, nil
		}
	}
}

func retainedProjectByteOrder(encoding string) binary.ByteOrder {
	switch encoding {
	case "UTF-16le":
		return binary.LittleEndian
	case "UTF-16be":
		return binary.BigEndian
	default:
		return nil
	}
}

// Read bounded chunks by the proven physical rowid without binding the oversized ID.
func retainedProjectIDChunks(ctx context.Context, q retainedProjectChunkReader, rowID int64) (*sql.Rows, error) {
	return q.QueryContext(ctx, `WITH RECURSIVE offsets(byte_offset) AS (
		SELECT 1 WHERE EXISTS(SELECT 1 FROM projects WHERE _rowid_=?1)
		UNION ALL SELECT byte_offset+?2 FROM offsets WHERE byte_offset+?2 <=
		(SELECT octet_length(id) FROM projects WHERE _rowid_=?1)
	) SELECT substr((SELECT CAST(id AS BLOB) FROM projects WHERE _rowid_=?1),byte_offset,?2) FROM offsets`, rowID, projectHandleChunkBytes)
}

// walkWideProjectID validates UTF-16 surrogate pairs across chunk boundaries.
func walkWideProjectID(ctx context.Context, q retainedProjectChunkReader, rowID int64, order binary.ByteOrder) (bool, error) {
	rows, err := retainedProjectIDChunks(ctx, q, rowID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var pending, seen bool
	for rows.Next() {
		var chunk sql.RawBytes
		if err := rows.Scan(&chunk); err != nil {
			return false, err
		}
		if len(chunk)%2 != 0 {
			return false, nil
		}
		seen = seen || len(chunk) != 0
		for i := 0; i < len(chunk); i += 2 {
			unit := order.Uint16(chunk[i:])
			low := unit >= 0xdc00 && unit <= 0xdfff
			if pending != low {
				return false, nil
			}
			pending = unit >= 0xd800 && unit <= 0xdbff
		}
	}
	err = rows.Err()
	return err == nil && seen && !pending, err
}
