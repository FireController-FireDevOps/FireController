package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
)

// RetainedProjectReadScope authorizes an explicitly retained GET even after
// archival. It still requires the specified live project role. The archive
// allowance is deliberately not returned on the authenticated scope.
func (s *Store) RetainedProjectReadScope(r *http.Request, permission string) (Scope, error) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead || permission != "write" && permission != "admin" {
		return Scope{}, Fail("forbidden", "The requested permission is unavailable.", 403)
	}
	scope, err := s.authenticate(r)
	if err != nil {
		return Scope{}, err
	}
	if scope.ProjectID == "" {
		return Scope{}, Fail("validation_failed", "A project identity is required.", 400)
	}
	check := scope
	check.allowArchived = true
	if err := s.authorize(r.Context(), s.db, check, permission); err != nil {
		return Scope{}, err
	}
	scope.admin = permission == "admin"
	return scope, nil
}

// ReadRetainedProject retains current write authority (or an explicit admin
// pin) within a query-only snapshot, even if the project is archived. This
// allowance is local to the read and cannot be passed to a mutation.
func (s *Store) ReadRetainedProject(ctx context.Context, scope Scope, fn func(context.Context, *sql.Tx) error) error {
	scope.allowArchived = true
	return s.ReadForWrite(ctx, scope, fn)
}

// ReadRetainedProjectCredentials keeps the same manager and its exact
// credential identity throughout one query-only roster page, including when
// the project is archived.
func (s *Store) ReadRetainedProjectCredentials(ctx context.Context, scope Scope, fn func(context.Context, *sql.Tx, string) error) error {
	scope.admin, scope.allowArchived = true, true
	return s.ReadRetainedProject(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		// ReadRetainedProject has already checked administrative rights in
		// this transaction. Resolve the same exact native bearer (including
		// delegated OAuth), not its scope's legacy hash representation.
		credential, err := credentialForScope(ctx, tx, scope)
		if err != nil {
			return err
		}
		if credential.principal != scope.PrincipalID {
			return invalidBearer()
		}
		return fn(ctx, tx, credential.id)
	})
}

// Use only for inspecting or disconnecting existing grants, not consent,
// binding changes, or other writes. Each affected project is checked by ID
// under the caller's current all-project management transaction.
func (s *Store) canManageExistingOAuthAppProject(ctx context.Context, tx *sql.Tx, approver OAuthApprover, project string) (bool, error) {
	if project == "" {
		return false, nil
	}
	scope := approver.scope(s, project)
	scope.allowArchived = true
	if err := s.authorize(ctx, tx, scope, "admin"); err != nil {
		var failure *Error
		if errors.As(err, &failure) && failure.Status < 500 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
