package coordimport_test

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/coordimport"
	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/inbox"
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

func TestCoordinationPhysicalSchemaChecksIndexConstraintsOnOwnedTables(t *testing.T) {
	for _, table := range []string{"state", "records", "batches", "messages"} {
		t.Run(table, func(t *testing.T) {
			f := newImportFixture(t)
			ctx := t.Context()
			// The fixture retains its canonical table and implicit keys.
			name := "coordination_import_" + table
			if _, err := f.store.DB().ExecContext(ctx, "CREATE INDEX coordination_project_lookup ON "+name+"(project_id)"); err != nil {
				t.Fatal(err)
			}
			if err := coordimport.ValidatePhysicalSchema(ctx, f.store.DB()); err != nil {
				t.Fatalf("canonical and nonunique lookup keys must be accepted: %v", err)
			}
			// Even a redundant explicit unique key is outside this catalog's
			// current supported constraint declarations.
			if _, err := f.store.DB().ExecContext(ctx, "CREATE UNIQUE INDEX coordination_extra_key ON "+name+"(project_id)"); err != nil {
				t.Fatal(err)
			}
			err := coordimport.ValidatePhysicalSchema(ctx, f.store.DB())
			var failure *core.Error
			if !errors.As(err, &failure) || failure.Code != "schema_invalid" {
				t.Fatalf("want schema_invalid for extra explicit key, got %v", err)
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
