package core

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/gorilla/securecookie"
)

// A family belongs to a single sign-in, across renewals, adoptions and
// project switches. Its random ID is never the public tab or login selector.
const browserMaximumAge = 90 * 24 * time.Hour

// browserRevocationsTable lists the browser sign-ins that Sign out ended.
const browserRevocationsTable = `CREATE TABLE browser_revocations(
 family TEXT PRIMARY KEY,
 expires_at INTEGER NOT NULL
) WITHOUT ROWID`

// This database starts with family revocations. No pre-upgrade cookies
// are valid, even when the selector and credential still exist.
func (s *Store) decodeBrowserCookie(codec *securecookie.SecureCookie, name, value string, claims *browserSessionClaims) bool {
	return codec.Decode(name, value, claims) == nil && (claims.Picture || claims.Family != "" && claims.ExpiresAt <= claims.Deadline)
}

// Commit the entire browser's sign-out before clearing any cookies. A failed
// transaction leaves the original cookies available to retry. Renewal never
// writes this table and can never remove a revocation.
func (s *Store) revokeBrowserFamilies(ctx context.Context, families map[string]int64) error {
	if len(families) == 0 {
		return nil
	}
	return s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM browser_revocations WHERE expires_at<=?`, time.Now().Unix()); err != nil {
			return err
		}
		for family, deadline := range families {
			if _, err := tx.ExecContext(ctx, `INSERT INTO browser_revocations(family,expires_at) VALUES(?,?) ON CONFLICT(family) DO NOTHING`, family, deadline); err != nil {
				return err
			}
		}
		return nil
	})
}

func currentSessionCredential(ctx context.Context, q querier, hash, family string) (bearerCredential, error) {
	var c bearerCredential
	match, args := credentialMatch(hash)
	if family != "" {
		match = "(" + match + ") AND NOT EXISTS (SELECT 1 FROM browser_revocations WHERE family=?)"
		args = append(args, family)
	}
	err := q.QueryRowContext(ctx, `SELECT c.id,c.principal_id,c.is_admin,
		EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=c.id)
		FROM credentials c WHERE `+match+` AND c.revoked=0`, args...).Scan(&c.id, &c.principal, &c.admin, &c.connector)
	if errors.Is(err, sql.ErrNoRows) {
		return bearerCredential{}, invalidBearer()
	}
	if err != nil {
		return bearerCredential{}, storageError(err)
	}
	return c, nil
}
