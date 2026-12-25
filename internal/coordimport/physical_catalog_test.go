package coordimport_test

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

type physicalCatalogReader struct {
	*sql.DB
	cancelCatalog bool
	inboxReads    int
}

func (r *physicalCatalogReader) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, "key='schema:inbox'") {
		r.inboxReads++
	}
	if r.cancelCatalog && strings.Contains(query, "FROM sqlite_schema") {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return r.DB.QueryRowContext(cancelled, query, args...)
	}
	return r.DB.QueryRowContext(ctx, query, args...)
}

func TestCoordinationPhysicalSchemaPreservesCatalogReadCancellation(t *testing.T) {
	f := newImportFixture(t)
	reader := &physicalCatalogReader{DB: f.store.DB(), cancelCatalog: true}
	if err := coordimport.ValidatePhysicalSchema(t.Context(), reader); !errors.Is(err, context.Canceled) {
		t.Fatalf("raw catalog read cause was lost: %v", err)
	}
}

func TestCoordinationPhysicalSchemaAndStartupAgreeOnOwnedIndexes(t *testing.T) {
	for _, table := range []string{"state", "records", "batches", "messages"} {
		t.Run(table, func(t *testing.T) {
			f := newImportFixture(t)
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

func TestJobOnlyCoordinationSnapshotDoesNotReadInboxStamp(t *testing.T) {
	f := newImportFixture(t)
	batch := preparedBatch(f.worker, 0)
	checked[coordimport.Receipt](t, f.apply(batch, f.preview(batch), "job-only-snapshot"), 200)
	reader := &physicalCatalogReader{DB: f.store.DB()}
	if err := coordimport.ValidateSnapshot(t.Context(), reader); err != nil {
		t.Fatal(err)
	}
	if reader.inboxReads != 0 {
		t.Fatal("job-only snapshot required an Inbox stamp")
	}
}

func TestMessageCoordinationSnapshotChecksCurrentInboxStamp(t *testing.T) {
	f := newImportFixture(t)
	recipient := f.workerFor(f.project, "Recipient")
	batch := messageBatch(f.worker, recipient, 0)
	batch.Messages[0].Body = "An ordinary retained message."
	checked[coordimport.Receipt](t, f.apply(batch, f.preview(batch), "message-current-inbox"), 200)
	reader := &physicalCatalogReader{DB: f.store.DB()}
	if err := coordimport.ValidateSnapshot(t.Context(), reader); err != nil {
		t.Fatal(err)
	}
	if reader.inboxReads != 1 {
		t.Fatalf("want one current Inbox stamp read, got %d", reader.inboxReads)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE metadata SET value=? WHERE key='schema:inbox'", strconv.Itoa(inbox.WorkerCreationSchemaVersion-1)); err != nil {
		t.Fatal(err)
	}
	reader.inboxReads = 0
	err := coordimport.ValidateSnapshot(t.Context(), reader)
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Code != "coordination_import_conflict" {
		t.Fatalf("same retained message with a predecessor Inbox stamp: want coordination_import_conflict, got %v", err)
	}
	if reader.inboxReads != 1 {
		t.Fatalf("want one predecessor Inbox stamp read, got %d", reader.inboxReads)
	}
}
