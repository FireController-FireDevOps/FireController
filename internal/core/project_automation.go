package core

import (
	"context"
	"database/sql"
	"errors"
)

// AuthenticatedCredentialID identifies the exact current credential behind an
// authenticated scope without exposing its token or hash. It grants no access.
func (s *Store) AuthenticatedCredentialID(ctx context.Context, tx *sql.Tx, scope Scope) (string, error) {
	permission := "read"
	if scope.Administrative() {
		permission = "admin"
	}
	if err := s.authorize(ctx, tx, scope, permission); err != nil {
		return "", err
	}
	// An OAuth sign-in presents its access token, not the credential's own.
	credential, err := currentCredential(ctx, tx, scope.tokenHash)
	if err != nil {
		return "", err
	}
	if credential.principal != scope.PrincipalID {
		return "", invalidBearer()
	}
	return credential.id, nil
}

// ProjectAutomationScope revalidates an explicitly retained project automation
// authorization. Callers obtain these identities from their own durable control
// record, never from an unauthenticated request. The exact credential must still
// grant project write and its attributed worker must remain active. Subsequent
// Store operations reauthorize the returned scope again at their boundary.
func (s *Store) ProjectAutomationScope(ctx context.Context, tx *sql.Tx, project, principal, worker, credential string) (Scope, error) {
	if project == "" || principal == "" || worker == "" || credential == "" {
		return Scope{}, Fail("forbidden", "Current project automation authorization is required.", 403)
	}
	var hash string
	err := tx.QueryRowContext(ctx, `SELECT token_sha256 FROM credentials WHERE id=? AND principal_id=? AND revoked=0`, credential, principal).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return Scope{}, Fail("forbidden", "The project automation authorization is no longer current.", 403)
	}
	if err != nil {
		return Scope{}, storageError(err)
	}
	scope := Scope{ProjectID: project, PrincipalID: principal, WorkerID: worker, tokenHash: hash, instanceID: s.instanceID, activeAutomation: true}
	if err := s.authorize(ctx, tx, scope, "write"); err != nil {
		return Scope{}, err
	}
	return scope, nil
}

// ProjectRequesterScope revalidates a retained request's requester for a
// follow-up the controller files on its behalf. It is ProjectAutomationScope
// with an optional worker: the credential must still grant project write and a
// named worker must still be active.
func (s *Store) ProjectRequesterScope(ctx context.Context, tx *sql.Tx, project, principal, worker, credential string) (Scope, error) {
	if worker != "" {
		return s.ProjectAutomationScope(ctx, tx, project, principal, worker, credential)
	}
	if project == "" || principal == "" || credential == "" {
		return Scope{}, Fail("forbidden", "Current project authorization is required.", 403)
	}
	var hash string
	err := tx.QueryRowContext(ctx, `SELECT token_sha256 FROM credentials WHERE id=? AND principal_id=? AND revoked=0`, credential, principal).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return Scope{}, Fail("forbidden", "The project authorization is no longer current.", 403)
	}
	if err != nil {
		return Scope{}, storageError(err)
	}
	scope := Scope{ProjectID: project, PrincipalID: principal, tokenHash: hash, instanceID: s.instanceID}
	if err := s.authorize(ctx, tx, scope, "write"); err != nil {
		return Scope{}, err
	}
	return scope, nil
}
