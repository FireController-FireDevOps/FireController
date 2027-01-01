package core

import (
	"context"
	"database/sql"
	"net/http"
)

// ProjectCreatorScope authorizes registering a project: the instance
// administrator, or a bearer credential (not a connector or browser session)
// that manages at least one active project. The scope has no project.
func (s *Store) ProjectCreatorScope(r *http.Request) (Scope, error) {
	scope, err := s.authenticate(r)
	if err != nil {
		return Scope{}, err
	}
	if scope.WorkerID != "" && scope.sessionProject == "" {
		return Scope{}, Fail("validation_failed", "Worker attribution requires a project.", 400)
	}
	if scope.sessionProject != "" || scope.readOnly || scope.ProjectID != "" {
		return Scope{}, Fail("forbidden", "Register projects with a bearer credential that manages a project.", 403)
	}
	id, err := s.creatorCredential(r.Context(), s.db, scope)
	if err != nil {
		return Scope{}, err
	}
	scope.admin = id == ""
	return scope, nil
}

// creatorCredential returns the creating credential's ID, or "" for the
// instance administrator, after rechecking its authority.
func (s *Store) creatorCredential(ctx context.Context, q querier, scope Scope) (string, error) {
	if scope.instanceID != s.instanceID || scope.tokenHash == "" {
		return "", invalidBearer()
	}
	credential, err := credentialForScope(ctx, q, scope)
	if err != nil {
		return "", err
	}
	if credential.principal != scope.PrincipalID {
		return "", invalidBearer()
	}
	if credential.admin {
		return "", nil
	}
	if credential.connector {
		return "", Fail("forbidden", "A connector credential cannot register projects; use a manager's own credential.", 403)
	}
	var manages bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM grants g WHERE g.credential_id=? AND g.can_read=1 AND g.can_write=1 AND g.can_manage=1
		AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=g.project_id))`, credential.id).Scan(&manages)
	if err != nil {
		return "", storageError(err)
	}
	if !manages {
		return "", Fail("forbidden", "Registering a project needs a credential that manages a project.", 403)
	}
	return credential.id, nil
}

// GrantProjectCreator rechecks the creator inside the registration
// transaction and gives a non-administrator creator manage on the new project.
func (s *Store) GrantProjectCreator(ctx context.Context, tx *sql.Tx, scope Scope, project string) (string, error) {
	id, err := s.creatorCredential(ctx, tx, scope)
	if err != nil || id == "" {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES(?,?,1,1,1)`, id, project)
	return id, err
}

// AuthorizeProjectCreator repeats the admission check for exact receipt replay.
func (s *Store) AuthorizeProjectCreator(ctx context.Context, tx *sql.Tx, scope Scope) error {
	_, err := s.creatorCredential(ctx, tx, scope)
	return err
}

// ProjectListScope admits native bearers without selecting a project or worker.
// ReadProjectList resolves the credential again in the listing snapshot.
func (s *Store) ProjectListScope(r *http.Request) (Scope, error) {
	scope, err := s.authenticate(r)
	if err != nil {
		return Scope{}, err
	}
	if scope.WorkerID != "" && scope.sessionProject == "" {
		return Scope{}, Fail("validation_failed", "Worker attribution requires a project.", 400)
	}
	if scope.nativeBearer == nil || scope.ProjectID != "" || scope.BrowserSession() {
		return Scope{}, Fail("forbidden", "List projects with a bearer credential.", 403)
	}
	return scope, nil
}
