package coordimport_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/coordimport"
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

func TestCoordinationPhysicalSchemaAllowsBatchLookupIndex(t *testing.T) {
	f := newImportFixture(t)
	if _, err := f.store.DB().ExecContext(t.Context(), "CREATE INDEX coordination_batch_source_lookup ON coordination_import_batches(source)"); err != nil {
		t.Fatal(err)
	}
	if err := coordimport.ValidatePhysicalSchema(t.Context(), f.store.DB()); err != nil {
		t.Fatalf("nonrestrictive lookup is compatible: %v", err)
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
}
