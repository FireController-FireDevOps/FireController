package core

import (
	"context"
	"strings"
	"time"
)

// A picture session lets the page picture browser open one project's pages as
// the caller who asked for the picture. It can only read, covers that project
// alone, lasts minutes and is never renewed. Every request still checks the
// caller's own current credential, project grant and worker, so it can show
// nothing the caller's bearer could not read, and it ends when that access does.
const PictureSessionLifetime = 2 * time.Minute

// PictureSession is the cookie the picture browser presents.
type PictureSession struct {
	CookieName, CookieValue                               string
	ProjectID, InstanceID, SessionID, ExpiresAt, WorkerID string
}

// CreatePictureSession mints a picture session from an already authorized
// bearer scope. Unlike an ordinary browser session it accepts a connector,
// whose worker binding then applies to every page read. secure selects the
// cookie of an HTTPS origin rather than a loopback one.
func (s *Store) CreatePictureSession(ctx context.Context, scope Scope, id string, secure bool) (PictureSession, error) {
	if !browserSessionID.MatchString(id) {
		return PictureSession{}, Fail("validation_failed", "Provide a 32-character lowercase hexadecimal session identity.", 400)
	}
	if scope.BrowserSession() || !ValidRetainedProjectID(scope.ProjectID) {
		return PictureSession{}, Fail("forbidden", "A page picture needs the caller's own project credential.", 403)
	}
	if err := s.authorize(ctx, s.db, scope, "read"); err != nil {
		return PictureSession{}, err
	}
	name := "fc-local-browser-" + id
	if secure {
		name = "__Host-fc-browser-" + id
	}
	claims := browserSessionClaims{SessionID: id, InstanceID: s.instanceID, ProjectID: scope.ProjectID, CredentialHash: scope.tokenHash,
		ExpiresAt: time.Now().Add(PictureSessionLifetime).Unix(), Picture: true, WorkerID: scope.WorkerID}
	value, err := s.browserSessionCodec().Encode(name, claims)
	if err != nil {
		return PictureSession{}, Fail("internal_error", "The page picture session could not be created.", 500)
	}
	return PictureSession{CookieName: name, CookieValue: value, ProjectID: claims.ProjectID, InstanceID: claims.InstanceID, SessionID: claims.SessionID, ExpiresAt: time.Unix(claims.ExpiresAt, 0).UTC().Format(time.RFC3339), WorkerID: claims.WorkerID}, nil
}

// browserClaimsShape checks the fields that depend on the kind of session.
func browserClaimsShape(claims browserSessionClaims, now time.Time) bool {
	if !claims.Picture {
		return claims.WorkerID == "" && browserCredentialHash.MatchString(claims.CredentialHash) && browserSessionExpiryValid(claims.ExpiresAt, now)
	}
	return claims.SignInSubsecond == 0 && !claims.AllowWrites && !claims.CanEditPresentation && claims.ProjectGrants == "" && len(claims.WorkerID) <= 128 &&
		browserCredentialHash.MatchString(strings.TrimPrefix(claims.CredentialHash, oauthHashMarker)) &&
		claims.ExpiresAt > now.Unix() && claims.ExpiresAt <= now.Add(PictureSessionLifetime+5*time.Second).Unix()
}
