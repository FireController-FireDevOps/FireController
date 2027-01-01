package coordimport_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

type physicalCatalogReader struct {
	*sql.DB
	cancelCatalog bool
}

func (r *physicalCatalogReader) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if r.cancelCatalog && strings.Contains(query, "FROM sqlite_schema") {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return r.DB.QueryRowContext(cancelled, query, args...)
	}
	return r.DB.QueryRowContext(ctx, query, args...)
}

func TestCoordinationPhysicalSchemaPreservesCatalogReadCancellation(t *testing.T) {
	f := newCatalogFixture(t)
	reader := &physicalCatalogReader{DB: f.store.DB(), cancelCatalog: true}
	if err := coordimport.ValidatePhysicalSchema(t.Context(), reader); !errors.Is(err, context.Canceled) {
		t.Fatalf("raw catalog read cause was lost: %v", err)
	}
}

func TestCoordinationPhysicalSchemaAndStartupAgreeOnOwnedIndexes(t *testing.T) {
	for _, table := range []string{"state", "records", "batches", "messages"} {
		t.Run(table, func(t *testing.T) {
			f := newCatalogFixture(t)
			ctx := t.Context()
			name := "coordination_import_" + table
			validators := map[string]func() error{
				"backup":  func() error { return coordimport.ValidatePhysicalSchema(ctx, f.store.DB()) },
				"startup": func() error { return coordimport.EnsureSchema(ctx, f.store) },
			}
			// The fixture retains its canonical table and implicit keys.
			if _, err := f.store.DB().ExecContext(ctx, "CREATE INDEX coordination_project_lookup ON "+name+"(project_id)"); err != nil {
				t.Fatal(err)
			}
			for label, validate := range validators {
				if err := validate(); err != nil {
					t.Fatalf("%s must accept canonical implicit keys and ordinary lookups: %v", label, err)
				}
			}
			for _, shape := range []struct{ name, declaration string }{
				{"unique", "CREATE UNIQUE INDEX coordination_optional ON " + name + "(project_id)"},
				{"partial", "CREATE INDEX coordination_optional ON " + name + "(project_id) WHERE project_id IS NOT NULL"},
				{"expression", "CREATE INDEX coordination_optional ON " + name + "(length(project_id))"},
			} {
				t.Run(shape.name, func(t *testing.T) {
					// Catalog-only checks on inert, disposable schema fixtures.
					if _, err := f.store.DB().ExecContext(ctx, shape.declaration); err != nil {
						t.Fatal(err)
					}
					defer func() {
						if _, err := f.store.DB().ExecContext(ctx, "DROP INDEX coordination_optional"); err != nil {
							t.Fatal(err)
						}
					}()
					for label, validate := range validators {
						err := validate()
						var failure *core.Error
						if !errors.As(err, &failure) || failure.Code != "schema_invalid" {
							t.Fatalf("%s must refuse extra %s metadata, got %v", label, shape.name, err)
						}
					}
				})
			}
		})
	}
}

type catalogFixture struct{ store *core.Store }

func newCatalogFixture(t *testing.T) *catalogFixture {
	t.Helper()
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, ensure := range []func(context.Context, *core.Store) error{jobs.EnsureSchema, inbox.EnsureSchema, coordimport.EnsureSchema} {
		if err := ensure(t.Context(), store); err != nil {
			t.Fatal(err)
		}
	}
	return &catalogFixture{store}
}
