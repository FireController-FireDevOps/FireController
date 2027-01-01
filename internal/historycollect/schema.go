package historycollect

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const Domain = "history_collection"
const SchemaVersion = 1

// EnsureSchema creates the current catalog on a fresh store or validates it on restart.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, Domain)
}
