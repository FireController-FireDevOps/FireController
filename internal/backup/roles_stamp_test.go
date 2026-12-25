package backup

import (
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestRolesInventoryAcceptsCanonicalTextStampAcrossRestart(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := inbox.EnsureRolesSchema(ctx, store); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := inbox.EnsureRolesSchema(ctx, store); err != nil {
		t.Fatal("canonical Roles startup recheck:", err)
	}
	var kind, stamp string
	if err := store.DB().QueryRowContext(ctx, `SELECT typeof(value),value FROM main.metadata WHERE key=?`, "schema:"+inbox.RolesDomain).Scan(&kind, &stamp); err != nil {
		t.Fatal(err)
	}
	if kind != "text" || stamp != "1" {
		t.Fatalf("normal Roles initializer stored type %q, value %q", kind, stamp)
	}
	if err := validateRolesInventory(ctx, store.DB(), true); err != nil {
		t.Fatal("canonical Roles backup admission:", err)
	}
}
