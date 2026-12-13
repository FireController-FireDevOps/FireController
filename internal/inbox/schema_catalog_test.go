package inbox

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/benhook1013/FireController/internal/core"
)

func TestInboxReservedCatalogAcrossObjectKinds(t *testing.T) {
	for _, installed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unstamped", true: "current"}[installed], func(t *testing.T) {
			ctx := t.Context()
			store, err := core.Open(ctx, filepath.Join(t.TempDir(), "state"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			validate := ValidateUninstalledSchema
			if installed {
				if err := EnsureSchema(ctx, store); err != nil {
					t.Fatal(err)
				}
				validate = ValidateCurrentPhysicalSchema
			}
			for _, ddl := range []string{
				"CREATE TABLE fixture_catalog (value INTEGER)",
				"CREATE INDEX fixture_catalog_lookup ON fixture_catalog(value)",
			} {
				if _, err := store.DB().ExecContext(ctx, ddl); err != nil {
					t.Fatal(err)
				}
			}
			if err := validate(ctx, store.DB()); err != nil {
				t.Fatalf("canonical catalog with unrelated fixture objects was refused: %v", err)
			}
			// A harmless fixture trigger occupies a reserved index name while
			// doing no persistent work. Different kinds can share a name.
			if _, err := store.DB().ExecContext(ctx, "CREATE TRIGGER INBOX_SENDER_PAGE AFTER INSERT ON fixture_catalog BEGIN SELECT 1; END"); err != nil {
				t.Fatal(err)
			}
			var failure *core.Error
			if err := validate(ctx, store.DB()); !errors.As(err, &failure) || failure.Code != "schema_invalid" {
				t.Fatalf("reserved-name metadata mismatch classified as %v", err)
			}
		})
	}
}
