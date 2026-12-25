package backup

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestRolesInventoryClassifiesAbsentAndInstalledCatalog(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := validateRolesInventory(ctx, store.DB(), false); err != nil {
		t.Fatal("clean absent Roles catalog:", err)
	}
	if err := inbox.EnsureRolesSchema(ctx, store); err != nil {
		t.Fatal("normal Roles installation:", err)
	}
	if err := validateRolesInventory(ctx, store.DB(), true); err != nil {
		t.Fatal("canonical installed Roles catalog:", err)
	}
	// These same ordinary owned objects cannot be treated as absent when
	// the domain stamp does not accompany them.
	backupCode(t, validateRolesInventory(ctx, store.DB(), false), "backup_invalid")

	reader, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	backupCode(t, validateRolesInventory(ctx, reader, false), "backup_unavailable")
}
