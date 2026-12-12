package coordimport

import (
	"context"
	"strconv"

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
	return core.ValidateSchemaObjects(ctx, db, Domain, currentSchema, matchSchemaDDL)
}
