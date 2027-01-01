// Package presentation owns provider-free project appearance and immutable history.
package presentation

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const Domain = "project_presentation"
const SchemaVersion = 3

func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, Domain)
}

// ValidateActiveWorkerDisplayRows requires an exact derived copy in both
// directions, within the same snapshot as startup or backup schema inspection.
func ValidateActiveWorkerDisplayRows(ctx context.Context, reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	var mismatch bool
	if err := reader.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM workers w
		WHERE NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM active_worker_display a WHERE a.project_id=w.project_id AND a.id=w.id))
		OR EXISTS(
		SELECT 1 FROM active_worker_display a
		LEFT JOIN workers w ON w.project_id=a.project_id AND w.id=a.id
		WHERE w.id IS NULL OR a.name IS NOT w.name COLLATE BINARY
		OR EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=a.project_id AND r.worker_id=a.id))`).Scan(&mismatch); err != nil {
		return core.NormalizeStorageError(err)
	}
	if mismatch {
		return core.Fail("schema_invalid", "Active worker display projection is unavailable.", 500)
	}
	return nil
}
