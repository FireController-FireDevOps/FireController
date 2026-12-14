package backup

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	sqlite3 "modernc.org/sqlite/lib"
)

type failInstalledStampRead struct {
	sqlReader
	cause error
}

func (r failInstalledStampRead) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "substr(key,8)") {
		return nil, r.cause
	}
	return r.sqlReader.QueryContext(ctx, query, args...)
}

type interruptInstalledRecoveryRead struct {
	sqlReader
	deadline context.Context
	query    string
}

func (r interruptInstalledRecoveryRead) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, r.query) {
		ctx = r.deadline
	}
	return r.sqlReader.QueryRowContext(ctx, query, args...)
}

func TestInstalledRecoveryReadDeadlineDistinguishedFromInvalidData(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	if status, err := readRecoveryStatus(ctx, f.store.DB()); err != nil || status.State != "ordinary" {
		t.Fatalf("canonical recovery status %q: %v", status.State, err)
	}
	expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	for _, query := range []string{"key='instance_id'", "key='signing_key'", "max(sequence)"} {
		t.Run(query, func(t *testing.T) {
			_, err := readRecoveryStatus(ctx, interruptInstalledRecoveryRead{f.store.DB(), expired, query})
			backupCode(t, err, "backup_unavailable")
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("read deadline lost: %v", err)
			}
		})
	}
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE metadata SET value='unknown-instance' WHERE key='instance_id'`); err != nil {
		t.Fatal(err)
	}
	_, err = readRecoveryStatus(ctx, tx)
	backupCode(t, err, "backup_invalid")
}

func TestInstalledMetadataStampReadClassifiesOperationalFailure(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	cause := coordinationReadFailure(sqlite3.SQLITE_IOERR_READ)
	_, err := validateSchemaMode(ctx, failInstalledStampRead{f.store.DB(), cause}, false, false, true)
	backupCode(t, err, "backup_unavailable")
	if !errors.Is(err, cause) {
		t.Fatalf("schema inventory lost the read cause: %v", err)
	}
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE metadata SET value='not-a-version' WHERE key='schema:reviews'`); err != nil {
		t.Fatal(err)
	}
	_, err = validateSchemaMode(ctx, tx, false, false, true)
	backupCode(t, err, "backup_invalid")
}

func TestInstalledQueueWindowEpochAdmission(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := validateInstalledQueueWindowEpoch(ctx, tx); err != nil {
		t.Fatalf("canonical queue window epoch: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch','ordinary malformed epoch')
 ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		t.Fatal(err)
	}
	backupCode(t, validateInstalledQueueWindowEpoch(ctx, tx), "backup_invalid")
}

func TestRetainedReviewInventoryReportsFullStorage(t *testing.T) {
	err := retainedReviewInventoryError(t.Context(), coordinationReadFailure(sqlite3.SQLITE_FULL))
	backupCode(t, err, "backup_unavailable")
	if !strings.Contains(err.Error(), "ran out of writable storage") {
		t.Fatalf("retained history did not identify full storage: %v", err)
	}
}
