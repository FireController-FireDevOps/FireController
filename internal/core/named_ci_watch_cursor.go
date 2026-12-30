package core

import (
	"context"
	"database/sql"
	"regexp"
	"time"
)

const namedCIWatchPendingIndex = `CREATE INDEX IF NOT EXISTS named_ci_watch_pending ON named_ci_watches(instance_id,expires_at,id) WHERE settled_at IS NULL`
const namedCIWatchPageLimit = 64

// NamedCIWatchCursor is an opaque in-process scan position, not a credential
// or a wire cursor. A zero cursor starts at the earliest unexpired watch.
type NamedCIWatchCursor struct{ expiresAt, id string }

var namedCIWatchID = regexp.MustCompile(`^ci_watch_[a-f0-9]{32}$`)

const namedCIWatchPendingQuery = `SELECT expires_at,id FROM named_ci_watches
 WHERE instance_id=? AND settled_at IS NULL AND expires_at>? AND (expires_at,id)>(?,?)
 ORDER BY expires_at,id LIMIT ?`

func (c NamedCIWatchCursor) valid() bool {
	if c == (NamedCIWatchCursor{}) {
		return true
	}
	stamp, err := time.Parse(time.RFC3339Nano, c.expiresAt)
	return err == nil && !stamp.IsZero() && ReceiptTimestamp(stamp) == c.expiresAt && namedCIWatchID.MatchString(c.id)
}

// PendingNamedCIWatchPage returns only candidate IDs and a keyset position. It
// grants no authority to read a watch, contact a provider or settle a notice.
// Reuse the returned position after each page, including a page of blocked
// watches. Reaching the end wraps once, allowing later watches to make
// progress even when earlier watches stay pending. An empty store returns
// an empty page and the zero position. Callers explicitly budget each step.
func (s *Store) PendingNamedCIWatchPage(ctx context.Context, after NamedCIWatchCursor, limit int) ([]string, NamedCIWatchCursor, error) {
	var ids []string
	var next NamedCIWatchCursor
	err := s.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		ids, next, err = pendingNamedCIWatchPage(ctx, tx, s.instanceID, time.Now(), after, limit)
		return err
	})
	if err != nil {
		return nil, NamedCIWatchCursor{}, err
	}
	return ids, next, nil
}

func pendingNamedCIWatchPage(ctx context.Context, tx *sql.Tx, instance string, now time.Time, after NamedCIWatchCursor, limit int) ([]string, NamedCIWatchCursor, error) {
	if instance == "" || limit < 1 || limit > namedCIWatchPageLimit || !after.valid() {
		return nil, NamedCIWatchCursor{}, Fail("validation_failed", "A bounded internal named CI scan is required.", 400)
	}
	read := func(after NamedCIWatchCursor) ([]string, NamedCIWatchCursor, error) {
		stamp := ReceiptTimestamp(now)
		if after == (NamedCIWatchCursor{}) || after.expiresAt < stamp {
			after = NamedCIWatchCursor{expiresAt: stamp}
		}
		rows, err := tx.QueryContext(ctx, namedCIWatchPendingQuery, instance, stamp, after.expiresAt, after.id, limit)
		if err != nil {
			return nil, NamedCIWatchCursor{}, err
		}
		defer rows.Close()
		ids := make([]string, 0, limit)
		var next NamedCIWatchCursor
		for rows.Next() {
			if err = rows.Scan(&next.expiresAt, &next.id); err != nil {
				return nil, NamedCIWatchCursor{}, err
			}
			if !next.valid() || next == (NamedCIWatchCursor{}) {
				return nil, NamedCIWatchCursor{}, Fail("storage_unavailable", "Stored named CI scan position is invalid.", 500)
			}
			ids = append(ids, next.id)
		}
		if err = rows.Err(); err != nil {
			return nil, NamedCIWatchCursor{}, err
		}
		return ids, next, nil
	}
	ids, next, err := read(after)
	if err == nil && len(ids) == 0 && after != (NamedCIWatchCursor{}) && after.expiresAt >= ReceiptTimestamp(now) {
		return read(NamedCIWatchCursor{})
	}
	return ids, next, err
}
