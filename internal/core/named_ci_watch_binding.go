package core

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
)

// NamedCIWatchReaderPin is the server-selected exact reader binding. It is
// neither wire input nor a credential and only participates in local checks.
type NamedCIWatchReaderPin struct {
	Capability  string
	Fingerprint string
	Revision    int64
	Account     int64
}

func (p NamedCIWatchReaderPin) valid() bool {
	_, err := hex.DecodeString(p.Fingerprint)
	return p.Capability != "" && len(p.Capability) <= 128 && len(p.Fingerprint) == 64 && strings.ToLower(p.Fingerprint) == p.Fingerprint && err == nil && p.Revision > 0 && p.Account > 0
}

func namedCIWatchNotFound() error {
	return Fail("not_found", "The named CI watch is unavailable.", 404)
}

// NamedCIWatchEnrollment seals the exact pre-provider local binding. It may
// guide a read with a configured provider, but proves no provider fact and
// grants no mutation. A later writer must independently recheck the snapshot.
type NamedCIWatchEnrollment struct {
	credential, project, worker string
	pauseRevision               int64
	pin                         NamedCIWatchReaderPin
	Repository                  string
	RepositoryID                int64
}

func (s *Store) staticNamedCIRegistrationOwner(ctx context.Context, tx *sql.Tx, scope Scope) (string, int64, error) {
	forbidden := func() error {
		return Fail("forbidden", "Durable CI watches require the current unpaused static worker connector.", 403)
	}
	// Coordinator/automation scopes, browser sessions, ordinary native
	// bearers, administrators and OAuth access do not confer this consent.
	if scope.ProjectID == "" || scope.WorkerID == "" || scope.WorkerID == AllWorkers ||
		scope.BrowserSession() || scope.automation != nil || scope.admin || scope.readOnly ||
		scope.allowArchived || scope.nativeBearer == nil || scope.nativeBearer.grantID != "" {
		return "", 0, forbidden()
	}
	if err := s.authorize(ctx, tx, scope, "write"); err != nil {
		return "", 0, err
	}
	credential, err := credentialForScope(ctx, tx, scope)
	if err != nil {
		return "", 0, err
	}
	if credential.admin || !credential.connector {
		return "", 0, forbidden()
	}
	revision, err := staticNamedCIConsent(ctx, tx, credential, scope.ProjectID, scope.WorkerID)
	return credential.id, revision, err
}

func staticNamedCIConsent(ctx context.Context, tx *sql.Tx, credential bearerCredential, project, worker string) (int64, error) {
	forbidden := func() error { return namedCIWatchNotFound() }
	if err := checkProjectNotArchived(ctx, tx, project); err != nil {
		return 0, err
	}
	// A revoked prior delegation must not become static consent. The OAuth
	// catalog is required here; unknown/invalid never means no prior grant.
	installed, err := OAuthSchemaInstalled(ctx, tx)
	if err != nil {
		return 0, err
	}
	if !installed {
		return 0, forbidden()
	}
	var delegated bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM oauth_grants WHERE credential_id=?)", credential.id).Scan(&delegated); err != nil {
		return 0, storageError(err)
	}
	if delegated {
		return 0, forbidden()
	}
	// Recheck the explicitly selected worker, never the first entry in a
	// credential's project roster. A wildcard grant does not choose a worker.
	binding, err := currentConnectorAccess(ctx, tx, credential, project, worker)
	if err != nil {
		return 0, err
	}
	if !binding.write || binding.ProjectID != project || binding.WorkerID != worker {
		return 0, forbidden()
	}
	var revision int64
	var paused bool
	err = tx.QueryRowContext(ctx, `SELECT revision,paused FROM worker_pause_state WHERE project_id=? AND worker_id=?`,
		project, worker).Scan(&revision, &paused)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, storageError(err)
	}
	if paused || (err == nil && revision < 1) {
		return 0, forbidden()
	}
	return revision, nil
}

func checkNamedCIWatchConfiguration(ctx context.Context, tx *sql.Tx, project string, pin NamedCIWatchReaderPin) error {
	var revision int64
	var capability string
	var paused bool
	err := tx.QueryRowContext(ctx, `SELECT revision,json_extract(body_json,'$.capability_id'),coalesce(json_extract(body_json,'$.paused'),0)
 FROM review_execution_config WHERE project_id=? ORDER BY revision DESC LIMIT 1`, project).Scan(&revision, &capability, &paused)
	if errors.Is(err, sql.ErrNoRows) {
		return namedCIWatchNotFound()
	}
	if err != nil {
		return storageError(err)
	}
	if paused || revision != pin.Revision || capability != pin.Capability {
		return namedCIWatchNotFound()
	}
	return nil
}

// PreflightNamedCIWatchEnrollment uses an existing authenticated scope and a
// bounded guarded write-preview snapshot. It does not take a writer.
func (s *Store) PreflightNamedCIWatchEnrollment(ctx context.Context, scope Scope, pin NamedCIWatchReaderPin) (NamedCIWatchEnrollment, error) {
	var request NamedCIWatchEnrollment
	if !pin.valid() {
		return request, namedCIWatchNotFound()
	}
	err := s.ReadForWrite(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		request.credential, request.pauseRevision, err = s.staticNamedCIRegistrationOwner(ctx, tx, scope)
		if err != nil {
			return err
		}
		if err = checkNamedCIWatchConfiguration(ctx, tx, scope.ProjectID, pin); err != nil {
			return err
		}
		request.project, request.worker, request.pin = scope.ProjectID, scope.WorkerID, pin
		return tx.QueryRowContext(ctx, `SELECT repository,github_repository_id FROM projects WHERE id=?`, scope.ProjectID).Scan(&request.Repository, &request.RepositoryID)
	})
	if err != nil {
		return NamedCIWatchEnrollment{}, err
	}
	return request, nil
}

type registeredNamedCIWatchIdentity struct {
	cimodel.NamedWatchIdentity
	ReaderPin               *NamedCIWatchReaderPin `json:"reader_pin,omitempty"`
	EnrollmentPauseRevision *int64                 `json:"enrollment_pause_revision,omitempty"`
}

// NamedCIWatchStatus is a bounded read projection, not evidence of a required
// gate, not permission to settle, and never includes credential or account IDs.
type NamedCIWatchStatus struct {
	ID        string  `json:"id"`
	ExpiresAt string  `json:"expires_at"`
	SettledAt *string `json:"settled_at,omitempty"`
}

var namedCIWatchID = regexp.MustCompile(`^ci_watch_[a-f0-9]{32}$`)

// ReadNamedCIWatchStatus returns only the authenticated owner's exact current
// watch. A real receipt is retained storage, not a new success verdict.
func (s *Store) ReadNamedCIWatchStatus(ctx context.Context, scope Scope, id string, pin NamedCIWatchReaderPin) (NamedCIWatchStatus, error) {
	var snapshot staticNamedCIWatchSnapshot
	if !pin.valid() || !namedCIWatchID.MatchString(id) {
		return snapshot.NamedCIWatchStatus, namedCIWatchNotFound()
	}
	err := s.ReadForWrite(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		return s.readNamedCIWatchStatusTx(ctx, tx, scope, id, pin, &snapshot)
	})
	if err != nil {
		return NamedCIWatchStatus{}, err
	}
	return snapshot.NamedCIWatchStatus, nil
}

type staticNamedCIWatchSnapshot struct {
	NamedCIWatchStatus
	identity   cimodel.NamedWatchIdentity
	credential string
}

// Writer and guarded read both go through the same exact current-scope,
// original credential, pause epoch, provider pin and comparison checks.
func (s *Store) readNamedCIWatchStatusTx(ctx context.Context, tx *sql.Tx, scope Scope, id string, pin NamedCIWatchReaderPin, snapshot *staticNamedCIWatchSnapshot) error {
	credential, revision, err := s.staticNamedCIRegistrationOwner(ctx, tx, scope)
	if err != nil {
		return err
	}
	return s.readNamedCIWatchExact(ctx, tx, scope.ProjectID, scope.WorkerID, credential, revision, id, pin, snapshot)
}

func (s *Store) readNamedCIWatchExact(ctx context.Context, tx *sql.Tx, project, worker, credential string, revision int64, id string, pin NamedCIWatchReaderPin, snapshot *staticNamedCIWatchSnapshot) error {
	if err := checkNamedCIWatchConfiguration(ctx, tx, project, pin); err != nil {
		return err
	}

	var raw, expires string
	var settled sql.NullString
	now := time.Now()
	err := tx.QueryRowContext(ctx, `SELECT identity_json,expires_at,settled_at FROM named_ci_watches
WHERE id=? AND instance_id=? AND project_id=? AND worker_id=? AND credential_id=? AND expires_at>?`,
		id, s.instanceID, project, worker, credential, ReceiptTimestamp(now)).Scan(&raw, &expires, &settled)
	if errors.Is(err, sql.ErrNoRows) {
		return namedCIWatchNotFound()
	}
	if err != nil {
		return storageError(err)
	}
	validExpiry, err := time.Parse(time.RFC3339Nano, expires)
	if err != nil || ReceiptTimestamp(validExpiry) != expires || !validExpiry.After(now) {
		return namedCIWatchNotFound()
	}
	var stored registeredNamedCIWatchIdentity
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &stored) != nil || !stored.NamedWatchIdentity.Valid() ||
		stored.ReaderPin == nil || *stored.ReaderPin != pin || stored.EnrollmentPauseRevision == nil ||
		*stored.EnrollmentPauseRevision != revision || stored.AccountID != pin.Account {
		return namedCIWatchNotFound()
	}
	var repo string
	var repositoryID int64
	if err := tx.QueryRowContext(ctx, `SELECT repository,github_repository_id FROM projects WHERE id=?`, project).Scan(&repo, &repositoryID); err != nil {
		return storageError(err)
	}
	if stored.RepositoryID != repositoryID || !strings.EqualFold(stored.Repository, repo) {
		return namedCIWatchNotFound()
	}
	if settled.Valid {
		stamp, err := time.Parse(time.RFC3339Nano, settled.String)
		if err != nil || ReceiptTimestamp(stamp) != settled.String || stamp.After(now) || !stamp.Before(validExpiry) {
			return namedCIWatchNotFound()
		}
		snapshot.SettledAt = &settled.String
	}
	snapshot.ID, snapshot.ExpiresAt = id, expires
	snapshot.identity, snapshot.credential = stored.NamedWatchIdentity, credential
	return nil
}
