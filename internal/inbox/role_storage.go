package inbox

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const RolesDomain = "project_roles"

const rolesSchemaVersion = 1

func EnsureRolesSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, RolesDomain)
}
