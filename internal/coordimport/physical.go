package coordimport

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func validateCurrentStamp(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	var version sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT CASE WHEN typeof(value)='text' THEN value END
 FROM metadata WHERE key='schema:coordination_import'`).Scan(&version); err != nil {
		return err
	}
	if !version.Valid {
		return core.Fail("schema_invalid", "The Coordination Import schema version must be stored as TEXT.", 500)
	}
	if version.String != strconv.Itoa(SchemaVersion) {
		return conflict()
	}
	return nil
}

// ValidatePhysicalSchema verifies the current key and constraint declarations
// before validating retained import rows.
func ValidatePhysicalSchema(ctx context.Context, db SnapshotReader) error {
	if err := validateCurrentStamp(ctx, db); err != nil {
		return err
	}
	// Keep raw catalog read errors so Backup can distinguish an I/O
	// failure from an incompatible (or missing) schema declaration.
	for _, object := range currentSchema {
		var name, kind, table string
		var ddl sql.NullString
		var count int
		err := db.QueryRowContext(ctx, `SELECT name,type,tbl_name,
CASE WHEN length(CAST(sql AS BLOB))<=16384 THEN sql END,count(*) OVER ()
FROM sqlite_schema WHERE name=? COLLATE NOCASE`, object.Name).Scan(&name, &kind, &table, &ddl, &count)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err != nil || count != 1 || name != object.Name || kind != object.Type ||
			table != object.Table || !ddl.Valid || !matchSchemaDDL(ddl.String, strings.TrimSuffix(object.SQL, ";")) {
			return core.Fail("schema_invalid", "The "+Domain+" schema has an incompatible "+object.Name+" definition.", 500)
		}
	}
	return validateOwnedIndexes(ctx, db)
}

// Both serving startup and offline inventory admit only ordinary lookup
// indexes in addition to the implicit keys covered by exact table DDL.
func validateOwnedIndexes(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	for _, object := range currentSchema {
		if object.Type != "table" {
			continue
		}
		var unsupported bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM pragma_index_list(?, 'main') AS i
WHERE i.origin='c' AND (
 i."unique"=1 OR i.partial=1 OR EXISTS(
  SELECT 1 FROM pragma_index_xinfo(i.name, 'main') AS key_info
  WHERE key_info."key"=1 AND key_info.cid<0
 )
)
)`, object.Name).Scan(&unsupported); err != nil {
			return err
		}
		if unsupported {
			return core.Fail("schema_invalid", "The "+Domain+" schema has an unsupported index on "+object.Name+".", 500)
		}
	}
	return nil
}
