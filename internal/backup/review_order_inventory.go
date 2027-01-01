package backup

import (
	"context"
	"database/sql"
	"strings"
)

func validateReviewOrderRows(ctx context.Context, db sqlReader) error {
	var damaged bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations WHERE typeof(allow_out_of_order)!='integer' OR allow_out_of_order NOT IN (0,1) LIMIT 1)`).Scan(&damaged); err != nil {
		if tx, owned := db.(*sql.Tx); owned {
			return snapshotReadError(ctx, tx, err, invalid())
		}
		return classifySchemaInventoryRead(ctx, err)
	}
	if damaged {
		return invalid()
	}
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations WHERE typeof(override_file_limit)!='integer' OR override_file_limit NOT IN (0,1) LIMIT 1)`).Scan(&damaged); err != nil {
		if tx, owned := db.(*sql.Tx); owned {
			return snapshotReadError(ctx, tx, err, invalid())
		}
		return classifySchemaInventoryRead(ctx, err)
	}
	if damaged {
		return invalid()
	}
	return nil
}
