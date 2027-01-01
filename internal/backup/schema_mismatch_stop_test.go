package backup

import (
	"context"
	"database/sql"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

type schemaMismatchDeployReader struct {
	sqlReader
	cancel context.CancelCauseFunc
}

func (r schemaMismatchDeployReader) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	// SQLite returns a real row from a schema query which cannot be cancelled
	// afterwards. The caller sees the deploy just before consuming the row.
	row := r.sqlReader.QueryRowContext(context.WithoutCancel(ctx), query, args...)
	r.cancel(backupphase.ErrCancelledByDeploy)
	return row
}

func (r schemaMismatchDeployReader) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	rows, err := r.sqlReader.QueryContext(context.WithoutCancel(ctx), query, args...)
	r.cancel(backupphase.ErrCancelledByDeploy)
	return rows, err
}

func TestSchemaKnownMismatchSurvivesRacingDeploy(t *testing.T) {
	f := newRestoreFixture(t)
	if _, err := f.store.DB().Exec("DROP INDEX job_creator_event"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	_, err := validateCatalog(ctx, schemaMismatchDeployReader{f.store.DB(), cancel})
	if context.Cause(ctx) != backupphase.ErrCancelledByDeploy {
		t.Fatal("the schema read did not race deploy", err)
	}
	backupCode(t, err, "backup_invalid")
	if managedStop(ctx, err) != backupphase.NoStop {
		t.Fatal("confirmed schema mismatch became deploy interruption", err)
	}
}
