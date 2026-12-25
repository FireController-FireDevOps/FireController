package backup

import (
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestInboxCatalogInventoryReadClassification(t *testing.T) {
	for _, version := range []int{0, inbox.WorkerCreationSchemaVersion} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			backupCode(t, inboxSchemaInventoryError(t.Context(),
				fmt.Errorf("inventory: %w", inbox.ErrSnapshotReadUnavailable), version), "backup_unavailable")
			backupCode(t, inboxSchemaInventoryError(t.Context(),
				core.Fail("schema_invalid", "Incompatible Inbox catalog.", 500), version), "backup_invalid")
		})
	}
}
