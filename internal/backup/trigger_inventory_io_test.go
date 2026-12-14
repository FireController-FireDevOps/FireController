package backup

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	sqlite3 "modernc.org/sqlite/lib"
)

type triggerCatalogReadFailure struct {
	sqlReader
	cause   error
	reached bool
}

func (r *triggerCatalogReadFailure) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "FROM sqlite_schema WHERE type='trigger'") {
		r.reached = true
		return nil, r.cause
	}
	return r.sqlReader.QueryContext(ctx, query, args...)
}

func TestTriggerInventoryPreservesOperationalReadError(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	cause := coordinationReadFailure(sqlite3.SQLITE_IOERR_READ)
	db := &triggerCatalogReadFailure{sqlReader: f.store.DB(), cause: cause}
	_, err := validateSchema(ctx, db, false)
	if !db.reached || ctx.Err() != nil {
		t.Fatalf("expected a trigger read failure without context cancellation: reached=%v context=%v", db.reached, ctx.Err())
	}
	backupCode(t, err, "backup_unavailable")
	if !errors.Is(err, cause) {
		t.Fatalf("trigger inventory lost the operational read cause: %v", err)
	}
}

func TestTriggerInventoryStillRejectsMissingDefinition(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if err := validateTriggers(ctx, db, 0, 0, 0, 0, 0, 0, nil, 0, 0, 0, false); err != nil {
		t.Fatalf("empty exact inventory: %v", err)
	}
	owned := []string{"CREATE TRIGGER local_fixture AFTER INSERT ON fixture BEGIN SELECT 1; END"}
	err = validateTriggers(ctx, db, 0, 0, 0, 0, 0, 0, owned, 0, 0, 0, false)
	backupCode(t, err, "backup_invalid")
}
