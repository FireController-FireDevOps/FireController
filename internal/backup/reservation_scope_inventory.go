package backup

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// A schema reader's original error is available to trusted callers through
// errors.Is/As, but its text must not escape the public backup classification.
type schemaInventoryReadFailure struct {
	classification error
	cause          error
	readCause      error // original read result before adding diagnostic context
}

func (e *schemaInventoryReadFailure) Error() string { return e.classification.Error() }
func (e *schemaInventoryReadFailure) Unwrap() []error {
	return []error{e.classification, e.cause}
}

func classifySchemaInventoryRead(ctx context.Context, cause error) error {
	readCause := cause
	classification := invalid()
	if ctx != nil && ctx.Err() != nil {
		classification = unavailable()
		if !errors.Is(cause, ctx.Err()) {
			cause = errors.Join(cause, ctx.Err())
		}
	} else if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) ||
		errors.Is(cause, sql.ErrTxDone) || errors.Is(cause, sql.ErrConnDone) || errors.Is(cause, driver.ErrBadConn) ||
		inbox.IsSnapshotReadUnavailable(cause) {
		classification = unavailable()
	}
	return &schemaInventoryReadFailure{classification: classification, cause: cause, readCause: readCause}
}

// validateReservationRows checks that only live CLI work carries an execution
// end time, and that the time can be read back.
func validateReservationRows(ctx context.Context, db sqlReader) error {
	endedRows, err := db.QueryContext(ctx, `SELECT CASE WHEN length(CAST(r.execution_ended_at AS BLOB))<=64 THEN r.execution_ended_at END,r.action_class,a.state FROM review_execution_reservations r JOIN review_execution_attempts a ON a.id=r.attempt_id WHERE r.execution_ended_at<>''`)
	if err != nil {
		return classifySchemaInventoryRead(ctx, err)
	}
	defer endedRows.Close()
	for endedRows.Next() {
		var at, channel, state string
		if err := endedRows.Scan(&at, &channel, &state); err != nil {
			return classifySchemaInventoryRead(ctx, err)
		}
		if channel != "cli" || (state != "active" && state != "uncertain") {
			return invalid()
		}
		if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
			return invalid()
		}
	}
	if err := endedRows.Err(); err != nil {
		return classifySchemaInventoryRead(ctx, err)
	}
	return nil
}
