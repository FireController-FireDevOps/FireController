package coordimport

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/benhook1013/FireController/internal/core"
)

// ValidatePhysicalSchema verifies the current key and constraint declarations
// before validating retained import rows.
func ValidatePhysicalSchema(ctx context.Context, db SnapshotReader) error {
	var version string
	if err := db.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='schema:coordination_import' AND typeof(value)='text'`).Scan(&version); err != nil {
		return err
	}
	if version != strconv.Itoa(SchemaVersion) {
		return conflict()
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
	// Exact table DDL covers canonical implicit keys. An explicit unique
	// index can still narrow otherwise valid imports on any owned table.
	for _, object := range currentSchema {
		if object.Type != "table" {
			continue
		}
		var extraUnique bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM pragma_index_list(?) WHERE "unique"=1 AND origin='c'
)`, object.Name).Scan(&extraUnique); err != nil {
			return err
		}
		if extraUnique {
			return core.Fail("schema_invalid", "The "+Domain+" schema has an unsupported unique index on "+object.Name+".", 500)
		}
	}
	return nil
}
