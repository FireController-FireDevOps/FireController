// Package projectmap implements project-scoped editorial maps and independent job references.
package projectmap

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// EnsureSchema runs during exclusive startup, after jobs.EnsureSchema.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, "project_map")
}

type mapSchemaReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}
