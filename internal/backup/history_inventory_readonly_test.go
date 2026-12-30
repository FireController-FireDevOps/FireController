package backup

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// ReadOnly chooses a deferred BEGIN in the SQLite driver rather than
// prohibiting writes. Measure accepted changes on the exact connection
// before rollback, including DML later undone by a validator and DDL.
type historyValidationWriteStamp struct {
	changes int64
	schema  int64
}

func readHistoryValidationWriteStamp(t *testing.T, ctx context.Context, tx *sql.Tx) historyValidationWriteStamp {
	t.Helper()
	var stamp historyValidationWriteStamp
	if err := tx.QueryRowContext(ctx, "SELECT total_changes(), (SELECT schema_version FROM pragma_schema_version)").Scan(&stamp.changes, &stamp.schema); err != nil {
		t.Fatal(err)
	}
	return stamp
}

func TestHistoryInventoryValidationDoesNotWriteWithinTransaction(t *testing.T) {
	f := historyInventoryRunOrderFixture(t)
	ctx := t.Context()
	tx, err := f.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	before := readHistoryValidationWriteStamp(t, ctx, tx)
	versions, err := validateSchema(ctx, tx, false)
	if err != nil || versions["reviews"] != core.BaselineDomainVersions()["reviews"] {
		t.Fatal("fixture was not on the installed Reviews baseline", versions, err)
	}
	var populated bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM review_run_memberships WHERE project_id=? AND pull_number=7)`, f.project).Scan(&populated); err != nil || !populated {
		t.Fatal("fixture lacked the archived run", err)
	}
	if err := reviews.ValidateHistoryReferences(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := reviews.ValidateCurrentRunOrder(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if after := readHistoryValidationWriteStamp(t, ctx, tx); after != before {
		t.Fatalf("history validation wrote inside transaction: before=%+v after=%+v", before, after)
	}
}

func TestHistoryInventoryWriteStampDetectsRolledBackWrites(t *testing.T) {
	f := historyInventoryRunOrderFixture(t)
	ctx := t.Context()
	beforeRows := backupRows(t, f.store.DB())
	for _, tc := range []struct {
		name, statement string
		dml, ddl        bool
	}{
		{"DML", "INSERT INTO metadata(key,value) VALUES('test:history_write_probe','synthetic')", true, false},
		{"DDL", "CREATE TABLE history_write_probe(value INTEGER)", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := f.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			before := readHistoryValidationWriteStamp(t, ctx, tx)
			if _, err := tx.ExecContext(ctx, tc.statement); err != nil {
				t.Fatal("test must exercise an accepted write on this driver", err)
			}
			after := readHistoryValidationWriteStamp(t, ctx, tx)
			if (after.changes != before.changes) != tc.dml || (after.schema != before.schema) != tc.ddl {
				t.Fatalf("write stamp did not detect expected mutation: before=%+v after=%+v", before, after)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(beforeRows, backupRows(t, f.store.DB())) {
				t.Fatal("rollback did not restore original rows")
			}
		})
	}
}
