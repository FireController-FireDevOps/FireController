package historycollect

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const Domain = "history_collection"
const SchemaVersion = 1

// EnsureSchema creates the current catalog on a fresh store or validates it on restart.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, Domain)
}
	if installed {
		return core.ValidateSchemaObjects(ctx, q, Domain, currentSchema, schemaMatches)
	}
	for _, object := range currentSchema {
		var occupied bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)`, object.Name).Scan(&occupied); err != nil {
			return core.NormalizeStorageError(err)
		}
		if occupied {
			return core.Fail("schema_invalid", "The history collection domain owns an unstamped storage object.", 500)
		}
	}
	return nil
}
