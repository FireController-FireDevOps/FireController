package core

import (
	"context"
	"database/sql"
	"time"
)

// The trigger covers personal, connector and OAuth issuance. Existing logins
// get a row on first use, with no invented creation time.
const credentialDatesTable = `CREATE TABLE credential_dates(credential_id TEXT PRIMARY KEY REFERENCES credentials(id) ON DELETE CASCADE,created_at TEXT NOT NULL DEFAULT '',last_used_at TEXT NOT NULL DEFAULT '')`
const credentialCreatedTrigger = `CREATE TRIGGER credential_created AFTER INSERT ON credentials BEGIN
 INSERT INTO credential_dates(credential_id,created_at) VALUES(NEW.id,strftime('%Y-%m-%dT%H:%M:%fZ','now'));
END`

// WithCredentialTracking starts the usage writer for the serving daemon.
// Offline tools and snapshots must not manufacture activity.
func WithCredentialTracking() OpenOption {
	return func(o *storeOptions) error { o.trackCredentialDates = true; return nil }
}

type credentialUse struct {
	id string
	at time.Time
}

// Never wait for storage or for queue space on an authentication path.
func (s *Store) observeCredential(id string) {
	select {
	case s.credentialUses <- credentialUse{id, time.Now()}:
	default:
	}
}

func (s *Store) trackCredentials() {
	ctx, cancel := context.WithCancel(context.Background())
	s.stopCredentials = cancel
	s.credentialUses = make(chan credentialUse, 256)
	s.credentialDone = make(chan struct{})
	go func() {
		defer close(s.credentialDone)
		expiry := make(map[string]time.Time)
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				for id, until := range expiry {
					if !now.Before(until) {
						delete(expiry, id)
					}
				}
			case use := <-s.credentialUses:
				if use.at.Before(expiry[use.id]) {
					continue
				}
				// Back off on contention. A restart can also find a recent stamp on disk.
				if s.saveCredentialUse(ctx, use) {
					expiry[use.id] = use.at.Add(time.Hour)
				} else {
					expiry[use.id] = use.at.Add(time.Minute)
				}
			}
		}
	}()
}

func (s *Store) saveCredentialUse(ctx context.Context, use credentialUse) bool {
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	var changed int64
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO credential_dates(credential_id,last_used_at) VALUES(?,?)
			ON CONFLICT(credential_id) DO UPDATE SET last_used_at=excluded.last_used_at
			WHERE credential_dates.last_used_at<=?`, use.id, ReceiptTimestamp(use.at), ReceiptTimestamp(use.at.Add(-time.Hour)))
		if err != nil {
			return err
		}
		changed, err = result.RowsAffected()
		return err
	})
	return err == nil && changed == 1
}
