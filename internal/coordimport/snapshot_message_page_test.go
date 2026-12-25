package coordimport_test

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
)

func TestPreparedSnapshotKeepsOrdinaryMessagesAcrossMappingPages(t *testing.T) {
	f := newImportFixture(t)
	recipient := f.workerFor(f.project, "Recipient")
	batch := messageBatch(f.worker, recipient, 0)
	base := batch.Messages[0]
	batch.Messages = batch.Messages[:0]
	for i := range 26 {
		item := base
		item.SourceKey = fmt.Sprintf("ordinary-message-%02d", i)
		batch.Messages = append(batch.Messages, item)
	}
	receipt := checked[coordimport.Receipt](t, f.apply(batch, f.preview(batch), "ordinary-messages"), 200)
	if len(receipt.MessageMappings) != 26 || receipt.Revision != 1 {
		t.Fatalf("ordinary batch did not retain 26 message mappings at revision 1: %d at revision %d", len(receipt.MessageMappings), receipt.Revision)
	}
	if err := coordimport.ValidateSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatalf("ordinary message pages failed plain snapshot admission: %v", err)
	}
	tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = coordimport.ValidateSnapshot(t.Context(), tx); err != nil {
		t.Fatalf("ordinary message pages failed transactional snapshot admission: %v", err)
	}
}
