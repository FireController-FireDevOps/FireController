package core

import (
	"context"
	"database/sql"
	"time"
)

// staticNamedCIWatchNotification carries the same timestamp as the committed
// receipt and the destination from revalidated authority, not provider input.
type staticNamedCIWatchNotification struct {
	watch           NamedCIWatch
	project, worker string
}

// staticNamedCIWatchNotificationDB intentionally provides no transaction
// controls. The notifier must do only DB operations via this handle.
type staticNamedCIWatchNotificationDB struct{ tx *sql.Tx }

func (db staticNamedCIWatchNotificationDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return db.tx.ExecContext(ctx, query, args...)
}
func (db staticNamedCIWatchNotificationDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return db.tx.QueryRowContext(ctx, query, args...)
}

// settleStaticNamedCIWatch only persists an exact match; it does not establish
// successful provider proof. An eventual caller must independently verify
// provider success and supply the exact identity through a trusted bridge.
// None of this is a background or wire entry point.
func (s *Store) settleStaticNamedCIWatch(ctx context.Context, expected staticNamedCIWatch, proven NamedCIWatchIdentity, notify func(context.Context, staticNamedCIWatchNotificationDB, staticNamedCIWatchNotification) error) (NamedCIWatch, error) {
	if notify == nil || !proven.valid() {
		return NamedCIWatch{}, Fail("validation_failed", "Exact named CI settlement evidence is required.", 400)
	}
	if expected.identity != proven {
		return NamedCIWatch{}, Fail("conflict", "The named CI evidence no longer matches its retained watch.", 409)
	}
	var watch NamedCIWatch
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var prior sql.NullString
		now := time.Now()
		if err := s.revalidateStaticNamedCIWatch(ctx, tx, expected, now, &prior); err != nil {
			return err
		}
		current := expected
		watch = NamedCIWatch{ID: current.id, Identity: current.identity, ExpiresAt: current.expiresAt}
		if prior.Valid {
			stamp, err := time.Parse(time.RFC3339Nano, prior.String)
			if err != nil || ReceiptTimestamp(stamp) != prior.String || prior.String >= current.expiresAt || stamp.After(now) {
				return Fail("storage_unavailable", "Stored named CI settlement receipt is invalid.", 500)
			}
			watch.SettledAt = &prior.String
			return nil
		}
		stamp := ReceiptTimestamp(now)
		result, err := tx.ExecContext(ctx, `UPDATE named_ci_watches SET settled_at=?
 WHERE id=? AND instance_id=? AND project_id=? AND worker_id=? AND credential_id=? AND expires_at=? AND settled_at IS NULL`,
			stamp, current.id, current.instance, current.project, current.worker, current.credential, current.expiresAt)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return namedCIWatchNotFound()
		}
		// Keep the returned receipt independent of mutations to notifier input.
		watch.SettledAt = &stamp
		notice := watch
		noticeStamp := stamp
		notice.SettledAt = &noticeStamp
		return notify(ctx, staticNamedCIWatchNotificationDB{tx}, staticNamedCIWatchNotification{notice, current.project, current.worker})
	})
	if err != nil {
		return NamedCIWatch{}, err
	}
	return watch, nil
}
