package core

import (
	"context"
	"database/sql"
)

// ReleaseKey names the source commit of the release that last served this
// database, so a backup says which release can restore it. The daemon records
// it after its schema upgrades and before it can create a backup.
const ReleaseKey = "release"

// RecordRelease stores the serving release's commit. A build that doesn't know
// its own commit removes the key rather than leave a predecessor's name.
func (s *Store) RecordRelease(ctx context.Context, commit string) error {
	return s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if commit == "" {
			_, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=?`, ReleaseKey)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, ReleaseKey, commit)
		return err
	})
}
