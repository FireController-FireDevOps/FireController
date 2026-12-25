package backup

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestActivationReviewPreflightRequiresRetainedDeliveryLinks(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	check := func() error {
		tx, err := f.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		versions, err := validateSchema(ctx, tx, true)
		if err != nil {
			t.Fatal("fixture catalog must remain current", err)
		}
		return validateActivationReviewProjections(ctx, tx, versions)
	}
	if err := check(); err != nil {
		t.Fatal("linked current catalog must pass preflight", err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `DELETE FROM review_queue_snapshots
 WHERE project_id=? AND snapshot_id=(SELECT snapshot_id FROM review_snapshots
 WHERE project_id=? AND revision=1)`, f.project, f.project); err != nil {
		t.Fatal(err)
	}
	var failure *core.Error
	if err := check(); !errors.As(err, &failure) || failure.Code != "schema_unsupported" {
		t.Fatalf("unlinked history must refuse activation, got %v", err)
	}
}
