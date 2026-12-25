package coordimport_test

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
)

func TestPreparedSnapshotKeepsOrdinaryJobsAcrossMappingPages(t *testing.T) {
	f := newImportFixture(t)
	for revision := range 2 {
		batch := preparedBatch(f.worker, int64(revision))
		base := batch.Jobs[0]
		base.Checkpoints = nil
		batch.Jobs = batch.Jobs[:0]
		first, last := revision*25, min((revision+1)*25, 26)
		for i := first; i < last; i++ {
			item := base
			item.SourceKey = fmt.Sprintf("ordinary-job-%02d", i)
			item.Title = fmt.Sprintf("Ordinary retained job %d", i)
			batch.Jobs = append(batch.Jobs, item)
		}
		receipt := checked[coordimport.Receipt](t,
			f.apply(batch, f.preview(batch), fmt.Sprintf("ordinary-job-page-%d", revision)), 200)
		if len(receipt.Mappings) != last-first || receipt.Revision != int64(revision+1) {
			t.Fatalf("ordinary batch did not retain expected job mappings: %d at revision %d", len(receipt.Mappings), receipt.Revision)
		}
	}
	var count int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM coordination_import_records").Scan(&count); err != nil || count != 26 {
		t.Fatalf("expected a second mapping page: %d (%v)", count, err)
	}
	tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = coordimport.ValidateSnapshot(t.Context(), tx); err != nil {
		t.Fatalf("ordinary valid mapping pages failed snapshot admission: %v", err)
	}
}
