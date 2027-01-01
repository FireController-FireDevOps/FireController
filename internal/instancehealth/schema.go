// Package instancehealth owns the schema for persistent instance health records.
package instancehealth

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const Domain = "instance_health"

func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, Domain)
}
