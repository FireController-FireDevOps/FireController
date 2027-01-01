package backup

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const managedRetentionDomain = "managed_backup_retention"
const managedUnusableDomain = "managed_backup_unusable"

// EnsureManagedSchema checks the local operator scheduling facts. These rows
// neither authorize provider work nor participate in worker events or receipts.
func EnsureManagedSchema(ctx context.Context, store *core.Store) error {
	if ctx == nil || store == nil {
		return unavailable()
	}
	for _, domain := range []string{"managed_backups", "managed_backup_publications", managedRetentionDomain, managedUnusableDomain} {
		if err := store.EnsureSchema(ctx, domain); err != nil {
			return err
		}
	}
	return nil
}
