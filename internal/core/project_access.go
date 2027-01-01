package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
)

// ProjectArchived reports whether a project is archived and since when.
func ProjectArchived(ctx context.Context, q querier, project string) (bool, string, error) {
	var at string
	err := q.QueryRowContext(ctx, `SELECT archived_at FROM project_archives WHERE project_id=?`, project).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", storageError(err)
	}
	return true, at, nil
}

func checkProjectNotArchived(ctx context.Context, q querier, project string) error {
	archived, _, err := ProjectArchived(ctx, q, project)
	if err != nil {
		return err
	}
	if archived {
		return Fail("project_archived", "This project is archived and read-only. A manager can restore it.", 409)
	}
	return nil
}

// ProjectLifecycleScope is AdminScope (project manager or instance
// administrator) that may also act on an archived project. Only archive,
// restore and delete use it.
func (s *Store) ProjectLifecycleScope(r *http.Request) (Scope, error) {
	scope, err := s.authenticate(r)
	if err != nil {
		return Scope{}, err
	}
	if scope.ProjectID == "" {
		return Scope{}, Fail("validation_failed", "A project identity is required.", 400)
	}
	scope.allowArchived = true
	if err = s.authorize(r.Context(), s.db, scope, "admin"); err != nil {
		return Scope{}, err
	}
	scope.admin = true
	return scope, nil
}

// CredentialMayJoin checks that a manager may add an existing credential to
// this project: the instance administrator, the caller's own credential, or
// a credential that already holds an active grant in another project the
// caller manages. It returns whether the credential is a connector.
func (s *Store) CredentialMayJoin(ctx context.Context, tx *sql.Tx, scope Scope, credentialID string) (bool, error) {
	var admin, revoked, connector bool
	err := tx.QueryRowContext(ctx, `SELECT is_admin,revoked,EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=credentials.id) FROM credentials WHERE id=?`, credentialID).Scan(&admin, &revoked, &connector)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (admin || revoked) {
		return false, Fail("not_found", "No active credential with that ID is available to you.", 404)
	}
	if err != nil {
		return false, storageError(err)
	}
	caller, err := currentCredential(ctx, tx, scope.tokenHash)
	if err != nil {
		return false, err
	}
	if caller.admin || caller.id == credentialID {
		return connector, nil
	}
	var shared bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM grants mine JOIN grants theirs ON theirs.project_id=mine.project_id
		WHERE mine.credential_id=? AND mine.can_manage=1 AND mine.project_id<>? AND theirs.credential_id=? AND theirs.can_read=1)`, caller.id, scope.ProjectID, credentialID).Scan(&shared)
	if err != nil {
		return false, storageError(err)
	}
	if !shared {
		return false, Fail("not_found", "No active credential with that ID is available to you.", 404)
	}
	return connector, nil
}
