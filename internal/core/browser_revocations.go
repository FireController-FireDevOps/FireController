package core

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/gorilla/securecookie"
)

// A family belongs to a single sign-in, across renewals, adoptions and
// project switches. Its random ID is never the public tab or login selector.
const browserMaximumAge = 90 * 24 * time.Hour
const browserRevocationsSchema = `CREATE TABLE IF NOT EXISTS browser_revocations(
 family TEXT PRIMARY KEY,
 expires_at INTEGER NOT NULL
) WITHOUT ROWID`

func (s *Store) initBrowserRevocations(ctx context.Context, conn *sql.Conn) error {
	// Like named CI watches, this is additive on the installed baseline.
	if _, err := conn.ExecContext(ctx, browserRevocationsSchema); err != nil {
		return storageError(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT OR IGNORE INTO metadata(key,value) VALUES('browser_cutover',?)`, time.Now().Unix()); err != nil {
		return storageError(err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='browser_cutover'`).Scan(&s.browserCutover); err != nil {
		return storageError(err)
	}
	return nil
}

// Old cookies have no family or birth time. For one idle window, pin their
// deadline to the first upgrade and group all renewals of the same selector.
// A late response from the old service then cannot undo a new sign-out.
func (s *Store) decodeBrowserCookie(codec *securecookie.SecureCookie, name, value string, claims *browserSessionClaims) bool {
	if codec.Decode(name, value, claims) == nil {
		return claims.Picture || (claims.Family != "" && claims.ExpiresAt <= claims.Deadline)
	}
	cutover := time.Unix(s.browserCutover, 0)
	if !time.Now().Before(cutover.Add(browserSessionLifetime)) || s.browserCodec("v1").Decode(name, value, claims) != nil {
		return false
	}
	mac := hmac.New(sha256.New, s.signingKey)
	mac.Write([]byte("firecontroller/browser-family/v1/" + claims.CredentialHash + "/" + claims.SessionID))
	claims.Family = hex.EncodeToString(mac.Sum(nil)[:16])
	claims.Deadline = cutover.Add(browserMaximumAge).Unix()
	return true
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

func (s *Store) browserFamilyRevoked(r *http.Request, family string) (bool, error) {
	var revoked bool
	err := s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM browser_revocations WHERE family=?)`, family).Scan(&revoked)
	if err != nil {
		return false, storageError(err)
	}
	return revoked, nil
}
