package backup

import (
	"context"
	"database/sql"
	"github.com/FireController-FireDevOps/FireController/internal/core"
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
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The first table is deliberately missing the required upsert key.
	if _, err := db.Exec("CREATE TABLE project_publications(slug TEXT)"); err != nil {
		t.Fatal(err)
	}
	for _, validate := range []struct {
		name string
		run  func(context.Context, sqlReader) error
	}{
		{"unique publication slug", validatePublicSiteIdentity},
		{"job update identity", validateJobUpdateIdentity},
		{"physical object", func(ctx context.Context, db sqlReader) error {
			matches, err := core.MatchesBaselineSchema(ctx, db)
			if err != nil {
				return err
			}
			if !matches {
				return invalid()
			}
			return nil
		}},
	} {
		t.Run(validate.name, func(t *testing.T) {
			backupCode(t, validate.run(t.Context(), db), "backup_invalid")
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			err := validate.run(ctx, schemaMismatchDeployReader{db, cancel})
			if context.Cause(ctx) != backupphase.ErrCancelledByDeploy {
				t.Fatal("the actual schema read did not race deploy", err)
			}
			backupCode(t, err, "backup_invalid")
			if managedStop(ctx, err) != backupphase.NoStop {
				t.Fatal("confirmed schema mismatch became deploy interruption", err)
			}
		})
	}
}
