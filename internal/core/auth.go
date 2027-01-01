package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Administrative reports whether this scope requires administrative authority.
// It is a requirement pin, not cached permission: Store reads, mutations and
// receipt replay still reauthorize the current credential at their boundary.
// A project-bound scope may use an explicit management grant; this never grants
// instance administration or access to another project.
func (scope Scope) Administrative() bool { return scope.admin }

// RequireAdministration pins the stronger authorization requirement for a
// trusted service entry point. It grants no authority: reads, mutations and
// receipt replay still authenticate this scope's current credential and grant.
func (scope Scope) RequireAdministration() Scope {
	scope.admin = true
	return scope
}

// CheckProjectAdministrator rechecks a retained background actor before work.
// Background records retain principal/project identity rather than a secret.
// Foreground operations must additionally use authenticated scoped Store calls.
func CheckProjectAdministrator(ctx context.Context, tx *sql.Tx, project, principal, worker string) error {
	if project == "" || principal == "" {
		return Fail("forbidden", "Project management permission is required.", 403)
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credentials c
        LEFT JOIN connector_credentials b ON b.credential_id=c.id
        WHERE c.principal_id=? AND c.revoked=0
        AND (b.credential_id IS NULL OR (c.is_admin=0 AND b.project_id=? AND b.worker_id IN (?,'*') AND EXISTS(
            SELECT 1 FROM workers w WHERE w.project_id=b.project_id AND w.id=? AND NOT EXISTS(
            SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id))))
        AND (c.is_admin=1 OR EXISTS(SELECT 1 FROM grants g WHERE g.credential_id=c.id AND g.project_id=? AND g.can_read=1 AND g.can_write=1 AND g.can_manage=1)))`, principal, project, worker, worker, project).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return Fail("forbidden", "Project management permission is required.", 403)
	}
	return nil
}

// IsInstanceAdministrator checks the same credential used by the authenticated
// transaction. Other credentials of that principal grant no authority here.
func IsInstanceAdministrator(ctx context.Context, tx *sql.Tx, scope Scope) (bool, error) {
	credential, err := credentialForScope(ctx, tx, scope)
	if err != nil {
		return false, err
	}
	return credential.principal == scope.PrincipalID && credential.admin && !credential.connector, nil
}

// IsBoundConnectorWorker checks worker authority on an already authorized
// transaction. Worker attribution on an ordinary bearer confers no authority.
func IsBoundConnectorWorker(ctx context.Context, tx *sql.Tx, scope Scope) (bool, error) {
	if scope.WorkerID == "" || scope.WorkerID == "*" {
		return false, nil
	}
	credential, err := credentialForScope(ctx, tx, scope)
	if err != nil {
		return false, err
	}
	if credential.principal != scope.PrincipalID || credential.admin || !credential.connector {
		return false, nil
	}
	var bound bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connector_credentials
 WHERE credential_id=? AND project_id=? AND worker_id=?)`,
		credential.id, scope.ProjectID, scope.WorkerID).Scan(&bound)
	if err != nil {
		return false, storageError(err)
	}
	return bound, nil
}

// Authenticate validates a current credential for instance identity inspection.
// Project data still requires Scope and administrative actions AdminScope.
func (s *Store) Authenticate(r *http.Request) (Scope, error) { return s.authenticate(r) }

func (s *Store) Scope(r *http.Request, permission string) (Scope, error) {
	scope, err := s.authorizedProjectScope(r, permission)
	if err != nil {
		return Scope{}, err
	}
	scope.workerContact = s.observeBoundedWorkerContact(r.Context(), scope)
	return scope, nil
}

func (s *Store) observeBoundedWorkerContact(lifetime context.Context, scope Scope) *workerContactRegistration {
	if _, ok := contactKey(scope); !ok {
		return nil
	}
	// Contact is optional: bound admission without shortening the request lifetime.
	admission, cancel := WorkerContactAdmissionContext(lifetime, workerControlContactTimeout)
	defer cancel()
	return s.observeWorkerContactWithAdmission(admission, lifetime, scope)
}

// ScopeWithLifetime separates bounded authentication from a trusted handler's
// request lifetime, notably for quiet streams. It grants no additional authority.
func (s *Store) ScopeWithLifetime(r *http.Request, permission string, lifetime context.Context) (Scope, error) {
	if lifetime == nil {
		return Scope{}, Fail("validation_failed", "A request lifetime is required.", 400)
	}
	scope, err := s.authorizedProjectScope(r, permission)
	if err != nil {
		return Scope{}, err
	}
	scope.workerContact = s.observeBoundedWorkerContact(lifetime, scope)
	return scope, nil
}

// authorizedProjectScope performs only the project-scope authorization. Its
// caller decides whether a separately bounded presence observation is useful.
func (s *Store) authorizedProjectScope(r *http.Request, permission string) (Scope, error) {
	if permission != "read" && permission != "write" {
		return Scope{}, Fail("forbidden", "The requested permission is unavailable.", 403)
	}
	scope, err := s.authenticate(r)
	if err != nil {
		return Scope{}, err
	}
	if scope.ProjectID == "" {
		return Scope{}, Fail("validation_failed", "A project identity is required.", 400)
	}
	if err = s.authorize(r.Context(), s.db, scope, permission); err != nil {
		return Scope{}, err
	}
	return scope, nil
}

// WakeManagerScope authorizes only a native bearer on a current project.
func (s *Store) WakeManagerScope(r *http.Request) (Scope, error) {
	if len(r.Header.Values("X-FC-Browser-Session")) != 0 || r.PathValue("project_id") == "" {
		return Scope{}, Fail("forbidden", "A project manager bearer is required for the Codex host feed.", 403)
	}
	scope, err := s.AdminScope(r)
	if err != nil {
		return Scope{}, err
	}
	// The native manager feed accepts canonical handles, not publication aliases.
	projectID, err := s.resolveProjectID(r.Context(), r.PathValue("project_id"), false)
	if err != nil {
		return Scope{}, err
	}
	if scope.BrowserSession() || projectID == "" || scope.ProjectID != projectID {
		return Scope{}, Fail("forbidden", "A project manager bearer is required for the Codex host feed.", 403)
	}
	return scope, nil
}

func (s *Store) AdminScope(r *http.Request) (Scope, error) {
	scope, err := s.authenticate(r)
	if err != nil {
		return Scope{}, err
	}
	if err = s.authorize(r.Context(), s.db, scope, "admin"); err != nil {
		return Scope{}, err
	}
	scope.admin = true
	s.observeBoundedWorkerContact(r.Context(), scope)
	return scope, nil
}

func (s *Store) authenticate(r *http.Request) (Scope, error) {
	selectors := r.Header.Values("X-FC-Browser-Session")
	expectedConnector := r.Header.Values(connectorIdentityHeader)
	if len(selectors) != 0 {
		if len(r.Header.Values("Authorization")) != 0 || len(expectedConnector) != 0 {
			return Scope{}, Fail("unauthorized", "Select one authentication method.", 401)
		}
		return s.authenticateBrowserSession(r)
	}
	token, err := bearerToken(r)
	if err != nil {
		return Scope{}, err
	}
	digest := tokenHash(token)
	credential, pin, err := resolveNativeBearer(r.Context(), s.db, digest, strings.HasPrefix(token, OAuthAccessPrefix))
	if err != nil {
		return Scope{}, err
	}
	if len(expectedConnector) > 1 || len(expectedConnector) == 1 && (!credential.connector || !s.matchesConnectorIdentity(pin, expectedConnector[0])) {
		return Scope{}, invalidBearer()
	}
	scope := Scope{ProjectID: r.PathValue("project_id"), WorkerID: r.Header.Get("X-FC-Worker"), tokenHash: digest, nativeBearer: &pin, instanceID: s.instanceID}
	if pin.grantID != "" {
		scope.tokenHash = oauthHashMarker + digest
	}
	clientSessions := r.Header.Values("X-FC-Session")
	if len(clientSessions) > 1 || len(clientSessions) == 1 && !validClientSession(clientSessions[0]) {
		return Scope{}, Fail("validation_failed", "Select at most one valid client connection identity.", 400)
	}
	if len(clientSessions) == 1 {
		scope.clientSession = clientSessions[0]
	}
	s.observeCredential(credential.id)
	scope.PrincipalID = credential.principal
	scope.connector = credential.connector
	if err := s.checkExpectedInstance(r); err != nil {
		return Scope{}, err
	}
	if len(r.Header.Values("X-FC-Worker")) > 1 || len(scope.WorkerID) > 128 {
		return Scope{}, Fail("validation_failed", "Select at most one valid worker identity.", 400)
	}
	if scope.ProjectID, err = s.resolveRequestProjectID(r, scope.ProjectID); err != nil {
		return Scope{}, err
	}
	return scope, nil
}

func (s *Store) checkExpectedInstance(r *http.Request) error {
	expected := r.Header.Values("X-FC-Instance")
	if len(expected) > 1 || len(expected) == 1 && (expected[0] == "" || len(expected[0]) > 128 || strings.TrimSpace(expected[0]) != expected[0] || !utf8.ValidString(expected[0]) || strings.IndexFunc(expected[0], func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0) {
		return Fail("validation_failed", "Select at most one valid expected instance identity.", 400)
	}
	if len(expected) == 1 && expected[0] != s.instanceID {
		return Fail("instance_mismatch", "The service instance differs from the bound profile; explicitly rebind before continuing.", 409)
	}
	return nil
}

// BrowserSession reports whether this scope is attenuated to a browser project.
func (scope Scope) BrowserSession() bool { return scope.sessionProject != "" || scope.readOnly }

// RequireScopedProjectManagementTx rechecks a same-project management grant.
// Browser sessions require an explicit grant even for a backing instance admin.
func (s *Store) RequireScopedProjectManagementTx(ctx context.Context, tx *sql.Tx, scope Scope, readProjection bool) error {
	if scope.ProjectID == "" {
		return Fail("forbidden", "Project management permission is required.", 403)
	}
	if readProjection {
		return s.authorize(ctx, tx, scope, "manage_read")
	}
	return s.authorize(ctx, tx, scope, "manage_write_scoped")
}

func (s *Store) authorize(ctx context.Context, q querier, scope Scope, permission string) error {
	// Request admission used to read permissions through the shared database
	// handle. A pinned identity and those permissions must share a snapshot.
	if db, ok := q.(*sql.DB); ok && scope.nativeBearer != nil {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return storageError(err)
		}
		defer tx.Rollback()
		return s.authorize(ctx, tx, scope, permission)
	}
	// An automation preflight remains a write-authorized operation even
	// when the caller needs only to read the current local snapshot.
	if binding := scope.automation; binding != nil {
		if scope.ProjectID != binding.project || scope.WorkerID != binding.worker {
			return Fail("forbidden", "The project automation scope cannot change its retained binding.", 403)
		}
		if permission == "read" {
			permission = "write"
		}
	}
	scopedManagement := permission == "manage_read" || permission == "manage_write_scoped"
	requiresManagement := permission == "admin" || scopedManagement
	if scope.BrowserSession() {
		if scope.expiresAt.IsZero() || !time.Now().Before(scope.expiresAt) {
			return Fail("unauthorized", "The browser session has expired; connect again.", 401)
		}
		if scope.sessionProject == "" || scope.ProjectID != scope.sessionProject || scope.readOnly && permission != "read" && permission != "manage_read" || requiresManagement && !scope.sessionManage {
			return Fail("forbidden", "The browser session does not permit this project operation.", 403)
		}
	}
	if scope.instanceID != s.instanceID || scope.tokenHash == "" {
		return invalidBearer()
	}
	credential, err := credentialForScope(ctx, q, scope)
	if err != nil {
		return err
	}
	if credential.principal != scope.PrincipalID {
		return invalidBearer()
	}
	if binding := scope.automation; binding != nil && credential.id != binding.credential {
		return Fail("forbidden", "The project automation authorization is no longer current.", 403)
	}
	// The unscoped inventory lists only current grants of the admitted
	// native credential. It cannot select a worker or perform a project read.
	if permission == "project_list" && scope.nativeBearer != nil && scope.ProjectID == "" && scope.WorkerID == "" && scope.automation == nil && !scope.BrowserSession() {
		return nil
	}
	if credential.connector {
		if scope.sessionProject != "" && !scope.picture || scope.WorkerID == "" {
			return Fail("forbidden", "The credential does not grant this project operation.", 403)
		}
		var matches bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connector_credentials WHERE credential_id=? AND project_id=? AND worker_id IN (?,'*'))`, credential.id, scope.ProjectID, scope.WorkerID).Scan(&matches); err != nil {
			return storageError(err)
		}
		if !matches {
			return Fail("forbidden", "The credential does not grant this project operation.", 403)
		}
		binding, err := currentConnectorAccess(ctx, q, credential, scope.ProjectID, scope.WorkerID)
		if err != nil {
			if IsRetiredConnectorBindingRefusal(err) && scope.nativeBearer != nil {
				return &retiredConnectorBindingRefusal{
					error: invalidBearer(), identity: *scope.nativeBearer,
					projectID: scope.ProjectID, workerID: scope.WorkerID,
				}
			}
			return err
		}
		// Validate the worker on the same snapshot as the grant. An earlier
		// worker match alone is not authority for a later binding.
		if binding.WorkerID != scope.WorkerID || permission == "write" && !binding.write || requiresManagement && (!binding.write || !binding.manage) {
			return Fail("forbidden", "The credential does not grant this project operation.", 403)
		}
		// currentConnectorAccess already requires an active bound worker.
		if permission != "read" && !scope.allowArchived {
			return checkProjectNotArchived(ctx, q, scope.ProjectID)
		}
		return nil
	}
	if permission == "admin" && !credential.admin && scope.ProjectID == "" {
		return Fail("forbidden", "Administrative permission is required.", 403)
	}
	if scope.ProjectID != "" {
		var exists int
		if err = q.QueryRowContext(ctx, "SELECT 1 FROM projects WHERE id=?", scope.ProjectID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
			return Fail("not_found", "The selected project is unavailable.", 404)
		} else if err != nil {
			return storageError(err)
		}
		if !credential.admin || scopedManagement && scope.BrowserSession() {
			var read, write, manage int
			err = q.QueryRowContext(ctx, "SELECT can_read,can_write,can_manage FROM grants WHERE credential_id=? AND project_id=?", credential.id, scope.ProjectID).Scan(&read, &write, &manage)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && (read != 1 || permission == "write" && write != 1 || requiresManagement && (manage != 1 || write != 1))) {
				return Fail("forbidden", "The credential does not grant this project operation.", 403)
			}
			if err != nil {
				return storageError(err)
			}
		}
		if permission != "read" && !scope.allowArchived {
			if err := checkProjectNotArchived(ctx, q, scope.ProjectID); err != nil {
				return err
			}
		}
		if scope.WorkerID != "" {
			var exists int
			err = q.QueryRowContext(ctx, "SELECT 1 FROM workers WHERE project_id=? AND id=?", scope.ProjectID, scope.WorkerID).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return Fail("not_found", "The selected worker is unavailable in this project.", 404)
			}
			if err != nil {
				return storageError(err)
			}
		}
	} else if scope.WorkerID != "" {
		return Fail("validation_failed", "Worker attribution requires a project.", 400)
	}
	if scope.automation != nil {
		return checkWorkerNotRetired(ctx, q, scope.ProjectID, scope.WorkerID)
	}
	return nil
}

func CheckWorker(ctx context.Context, tx *sql.Tx, projectID, workerID string) error {
	var exists int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM workers WHERE project_id=? AND id=?", projectID, workerID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return Fail("not_found", "The worker is unavailable in this project.", 404)
	}
	if err != nil {
		return storageError(err)
	}
	return nil
}
