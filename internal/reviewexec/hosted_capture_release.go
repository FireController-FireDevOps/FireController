package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// HostedCaptureReleaseDomain names the schema that records Hosted capture
// files whose bytes were deliberately removed after their review completed.
const HostedCaptureReleaseDomain = "review_hosted_capture_releases"

// HostedCaptureReleaseGrace keeps every capture of a completed review for a
// short window after its evidence was recorded.
const HostedCaptureReleaseGrace = 72 * time.Hour

// ReleasedHostedCapture identifies one capture file that is no longer retained.
type ReleasedHostedCapture struct {
	AttemptID     string
	CaptureSHA256 string
}

// HostedCaptureRetention is how long every remaining capture of a finished
// attempt is kept after its last state change. After it, the files of a
// completed, failed, held, cancelled or rate-limited attempt are all released:
// findings, adjudication and observation metadata stay in the database, but
// late recovery from the raw provider bytes is no longer possible.
const HostedCaptureRetention = 30 * 24 * time.Hour

// captureRetention reads settings.retention.capture_days in tx; an
// unreadable value keeps HostedCaptureRetention.
func captureRetention(ctx context.Context, tx *sql.Tx) time.Duration {
	days, err := opvars.IntSetting(ctx, tx, "", settingsmodel.CaptureDays)
	if err != nil || days < 1 {
		return HostedCaptureRetention
	}
	return time.Duration(days) * 24 * time.Hour
}

func captureRetentionDB(ctx context.Context, db *sql.DB) time.Duration {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return HostedCaptureRetention
	}
	defer tx.Rollback()
	return captureRetention(ctx, tx)
}

// HostedTerminalAttemptStates lists attempt states with no further transition.
const hostedTerminalAttemptStates = `('completed','failed','held','cancelled','rate_limited')`

// releasableHostedCaptures selects two kinds of capture.
//
// Superseded polling captures of completed reviews, once the evidence is past
// the grace window. Never selected here: the capture the recorded evidence (and
// its findings) came from, the attempt's latest observation, a capture a Hosted
// continuation points at, and any capture of an attempt that is not completed.
//
// Every capture of a finished attempt whose last transition is older than
// HostedCaptureRetention, except while a Hosted continuation from it has not
// yet started its child. Running and uncertain attempts are never selected.
//
// narrow limits both rules to some observations o; it may bind arguments.
func releasableHostedCaptures(narrow string) string {
	if narrow != "" {
		narrow = "\nAND " + narrow
	}
	return `SELECT attempt_id,capture_sha256 FROM (
SELECT o.attempt_id,o.capture_sha256 FROM review_hosted_observations o
JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.state='completed'
JOIN review_execution_evidence e ON e.attempt_id=o.attempt_id
WHERE o.position<(SELECT max(position) FROM review_hosted_observations l WHERE l.attempt_id=o.attempt_id)
AND json_extract(e.body_json,'$.capture.hosted') IS NOT NULL
AND o.capture_sha256<>json_extract(e.body_json,'$.capture.capture_sha256')
AND json_extract(e.body_json,'$.recorded_at')<?
AND NOT EXISTS(SELECT 1 FROM review_hosted_continuations c WHERE c.root_attempt=o.attempt_id AND c.capture_sha256=o.capture_sha256)` + narrow + `
UNION
SELECT o.attempt_id,o.capture_sha256 FROM review_hosted_observations o
JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.state IN ` + hostedTerminalAttemptStates + `
WHERE (SELECT max(julianday(t.created_at)) FROM review_execution_transitions t WHERE t.attempt_id=o.attempt_id)<julianday(?)
AND NOT EXISTS(SELECT 1 FROM review_hosted_continuations c WHERE c.root_attempt=o.attempt_id AND c.child_operation IS NULL)
AND NOT EXISTS(SELECT 1 FROM review_operations u WHERE u.id=o.operation_id AND ` + hostedUnreadUndecidedFor("u") + ` AND NOT ` + hostedPullClosedFor("u") + `)` + narrow + `
) x WHERE NOT EXISTS(SELECT 1 FROM review_hosted_capture_releases r WHERE r.attempt_id=x.attempt_id AND r.capture_sha256=x.capture_sha256)
ORDER BY attempt_id,capture_sha256 LIMIT ?`
}

// HostedCaptureReleaseValidSQL is true for a release row r that one of the two
// rules above allows, judged only from stored rows so backup validation can
// check it without a clock: a completed attempt's superseded non-evidence poll,
// or any capture of a finished attempt released at least HostedCaptureRetention
// after its last transition.
const HostedCaptureReleaseValidSQL = `(a.state IN ` + hostedTerminalAttemptStates + ` AND julianday(r.released_at)-(SELECT max(julianday(t.created_at)) FROM review_execution_transitions t WHERE t.attempt_id=r.attempt_id)>=30
AND NOT EXISTS(SELECT 1 FROM review_hosted_continuations c WHERE c.root_attempt=r.attempt_id AND c.child_operation IS NULL))
OR (a.state='completed' AND e.id IS NOT NULL AND o.capture_sha256<>json_extract(e.body_json,'$.capture.capture_sha256')
AND o.position<(SELECT max(position) FROM review_hosted_observations l WHERE l.attempt_id=r.attempt_id))`

// ReleaseHostedCaptures durably records up to limit newly releasable captures
// and returns them. The search visits every retained observation, so it runs on
// a reader; the write only checks the found captures again. Callers remove the
// files only after this commits; a crash in between leaves a released file that
// a later sweep removes.
func ReleaseHostedCaptures(ctx context.Context, store *core.Store, now time.Time, limit int) ([]ReleasedHostedCapture, error) {
	return ReleaseHostedCapturesAfter(ctx, store, now, limit, nil)
}

// ReleaseHostedCapturesAfter is the same durable batch operation, optionally
// seeking after the last key committed in this sweep. The cursor is not
// persisted and cannot replace the release ledger after interruption.
func ReleaseHostedCapturesAfter(ctx context.Context, store *core.Store, now time.Time, limit int, after *ReleasedHostedCapture) ([]ReleasedHostedCapture, error) {
	var released []ReleasedHostedCapture
	if store == nil || limit <= 0 {
		return nil, core.Fail("validation_failed", "Use a positive release batch.", 400)
	}
	cutoff := now.Add(-HostedCaptureReleaseGrace).UTC().Format(time.RFC3339Nano)
	stamp := now.UTC().Format(time.RFC3339Nano)
	query := func(ctx context.Context, tx *sql.Tx, narrow string, bound ...any) ([]ReleasedHostedCapture, error) {
		aged := now.Add(-captureRetention(ctx, tx)).UTC().Format(time.RFC3339Nano)
		args := append([]any{cutoff}, bound...)
		args = append(append(args, aged), bound...)
		rows, err := tx.QueryContext(ctx, releasableHostedCaptures(narrow), append(args, limit)...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []ReleasedHostedCapture
		for rows.Next() {
			var r ReleasedHostedCapture
			if err := rows.Scan(&r.AttemptID, &r.CaptureSHA256); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}
	var found []ReleasedHostedCapture
	err := store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		if after != nil {
			found, err = query(ctx, tx, "(o.attempt_id,o.capture_sha256)>(?,?)", after.AttemptID, after.CaptureSHA256)
		} else {
			found, err = query(ctx, tx, "")
		}
		return err
	})
	if err != nil || len(found) == 0 {
		return nil, err
	}
	keys := make([][2]string, len(found))
	for i, r := range found {
		keys[i] = [2]string{r.AttemptID, r.CaptureSHA256}
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	err = store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		released, err = query(ctx, tx, "(o.attempt_id,o.capture_sha256) IN (SELECT json_extract(value,'$[0]'),json_extract(value,'$[1]') FROM json_each(?))", string(encoded))
		if err != nil {
			return err
		}
		for _, r := range released {
			if _, err := tx.ExecContext(ctx, `INSERT INTO review_hosted_capture_releases(attempt_id,capture_sha256,released_at) VALUES(?,?,?)`, r.AttemptID, r.CaptureSHA256, stamp); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return released, nil
}

// ReleasedHostedCaptures lists every released capture, for idempotent file
// removal after an interrupted pass.
func ReleasedHostedCaptures(ctx context.Context, db *sql.DB) ([]ReleasedHostedCapture, error) {
	rows, err := db.QueryContext(ctx, `SELECT attempt_id,capture_sha256 FROM review_hosted_capture_releases ORDER BY attempt_id,capture_sha256`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReleasedHostedCapture
	for rows.Next() {
		var r ReleasedHostedCapture
		if err := rows.Scan(&r.AttemptID, &r.CaptureSHA256); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
