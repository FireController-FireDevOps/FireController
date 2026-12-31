package core

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/securecookie"
)

// A family belongs to a single sign-in, across renewals, adoptions and
// project switches. Its random ID is never the public tab or login selector.
const browserMaximumAge = 90 * 24 * time.Hour

// browserLegacyLifetime is how long a cookie from before the cutover could
// last. It stays fixed, so a longer session lifetime never revives old cookies.
const browserLegacyLifetime = 24 * time.Hour

// browserRevocationsTable lists the browser sign-ins that Sign out ended.
const browserRevocationsTable = `CREATE TABLE browser_revocations(
 family TEXT PRIMARY KEY,
 expires_at INTEGER NOT NULL
) WITHOUT ROWID`

// browserRevocationsStep upgrades oauth v1 to v2, so Sign out ends a sign-in on
// the server. It joins an existing domain because a release that doesn't know a
// new one would start on this database and accept signed-out sessions. The time
// lets cookies from before the upgrade last out their day (decodeBrowserCookie).
// Remove it after it is live.
func browserRevocationsStep(now time.Time) []string {
	return []string{
		browserRevocationsTable,
		`INSERT INTO metadata(key,value) VALUES('browser_cutover','` + strconv.FormatInt(now.Unix(), 10) + `')`,
	}
}

// loadBrowserCutover reads when sign-out moved to the server. A database made
// since then has no such time, and accepts no older cookies.
func (s *Store) loadBrowserCutover(ctx context.Context) error {
	err := s.db.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='browser_cutover'`).Scan(&s.browserCutover)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return storageError(err)
	}
	return nil
}

// decodeBrowserCookie also accepts a cookie from before the upgrade, for the
// day it can still last. It has no family or birth time, so its deadline runs
// from the upgrade and all renewals of one selector share a family. A late
// response from the old service then cannot undo a new sign-out.
func (s *Store) decodeBrowserCookie(codec *securecookie.SecureCookie, name, value string, claims *browserSessionClaims) bool {
	cutover := time.Unix(s.browserCutover, 0)
	oldest := cutover.Add(browserMaximumAge).Unix()
	if codec.Decode(name, value, claims) == nil {
		// A sign-in from before the cutover was made by this release and then
		// rolled back, which dropped the record of what was signed out.
		return claims.Picture || (claims.Family != "" && claims.ExpiresAt <= claims.Deadline && claims.Deadline >= oldest)
	}
	if !time.Now().Before(cutover.Add(browserLegacyLifetime)) || s.browserCodec("v1").Decode(name, value, claims) != nil {
		return false
	}
	mac := hmac.New(sha256.New, s.signingKey)
	mac.Write([]byte("firecontroller/browser-family/v1/" + claims.CredentialHash + "/" + claims.SessionID))
	claims.Family = hex.EncodeToString(mac.Sum(nil)[:16])
	claims.Deadline = oldest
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
