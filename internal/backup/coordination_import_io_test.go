package backup

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	sqlite3 "modernc.org/sqlite/lib"
)

type coordinationReadFailure int

func (e coordinationReadFailure) Error() string { return "synthetic SQLite read failure" }
func (e coordinationReadFailure) Code() int     { return int(e) }

func TestCoordinationImportInventoryErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{fmt.Errorf("while reading: %w", coordinationReadFailure(sqlite3.SQLITE_IOERR_READ)), "backup_unavailable"},
		{fmt.Errorf("while checking Inbox catalog: %w", inbox.ErrSnapshotReadUnavailable), "backup_unavailable"},
		{core.Fail("schema_invalid", "synthetic catalog mismatch", 500), "backup_invalid"},
		{coordinationReadFailure(sqlite3.SQLITE_CORRUPT), "backup_invalid"},
		{core.Fail("coordination_import_conflict", "synthetic mapping mismatch", 409), "backup_invalid"},
	} {
		var failure *core.Error
		if err := coordinationImportInventoryError(t.Context(), tc.err); !errors.As(err, &failure) || failure.Code != tc.code {
			t.Fatalf("classification %v: got %v, want %s", tc.err, err, tc.code)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, want := coordinationImportInventoryError(ctx, coordinationReadFailure(sqlite3.SQLITE_IOERR_READ)), checkContext(ctx); !errors.Is(got, want) && got.Error() != want.Error() {
		t.Fatalf("cancellation: got %v, want %v", got, want)
	}
}
