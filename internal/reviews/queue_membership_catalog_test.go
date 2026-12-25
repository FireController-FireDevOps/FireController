package reviews

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestQueueMembershipCatalogAllowsLookupIndexesButNotAdditionalUniqueness(t *testing.T) {
	for _, table := range []struct{ name, key, lookup string }{
		{"review_queue_versions", "project_id,id", "id"},
		{"review_queue_snapshots", "project_id,snapshot_id", "snapshot_id"},
	} {
		t.Run(table.name, func(t *testing.T) {
			ctx := t.Context()
			store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err := EnsureSchema(ctx, store); err != nil {
				t.Fatal(err)
			}
			if _, err := store.DB().ExecContext(ctx, "CREATE INDEX fixture_queue_lookup ON "+table.name+"("+table.lookup+")"); err != nil {
				t.Fatal(err)
			}
			validate := func() error { return ValidateQueueMembershipSchema(ctx, store.DB()) }
			startup := func() error { return EnsureQueueMembershipSchema(ctx, store) }
			for _, check := range []func() error{validate, startup} {
				if err := check(); err != nil {
					t.Fatalf("ordinary lookup index should be allowed: %v", err)
				}
			}
			// Duplicate the existing key rather than changing which rows
			// this isolated catalog would allow an application to write.
			if _, err := store.DB().ExecContext(ctx, "CREATE UNIQUE INDEX fixture_redundant_key ON "+table.name+"("+table.key+")"); err != nil {
				t.Fatal(err)
			}
			for _, check := range []func() error{validate, startup} {
				var failure *core.Error
				if err := check(); !errors.As(err, &failure) || failure.Code != "schema_invalid" {
					t.Fatalf("additional uniqueness should be rejected: %v", err)
				}
			}
		})
	}
}
