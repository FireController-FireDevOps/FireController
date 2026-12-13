package core

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// MaxConnectorProjects bounds the project bindings of one connector.
const MaxConnectorProjects = 16

const MaxConnectorWorkers = 16
const maxActingWorkers = 200
const AllWorkers = "*"

// ConnectorCredentialSchemaSQL returns the binding catalog for the current worker roster.
func ConnectorCredentialSchemaSQL() []string {
	return []string{
		`CREATE TABLE connector_credentials (
		credential_id TEXT NOT NULL REFERENCES credentials(id),
		project_id TEXT NOT NULL CHECK(project_id<>''),
		worker_id TEXT NOT NULL CHECK(worker_id<>''),
		PRIMARY KEY (credential_id,project_id,worker_id),
		FOREIGN KEY (credential_id,project_id) REFERENCES grants(credential_id,project_id)
	)`,
		`CREATE TRIGGER connector_binding_update BEFORE UPDATE ON connector_credentials
	BEGIN SELECT RAISE(ABORT, 'immutable connector binding'); END`,
		`CREATE TRIGGER connector_binding_insert BEFORE INSERT ON connector_credentials
	WHEN EXISTS (SELECT 1 FROM connector_credentials WHERE credential_id=NEW.credential_id AND project_id=NEW.project_id AND (worker_id=NEW.worker_id OR worker_id='*' OR NEW.worker_id='*'))
	OR (SELECT count(*) FROM connector_credentials WHERE credential_id=NEW.credential_id AND project_id=NEW.project_id)>=16
	OR NOT EXISTS (SELECT 1 FROM connector_credentials WHERE credential_id=NEW.credential_id AND project_id=NEW.project_id)
	AND (SELECT count(DISTINCT project_id) FROM connector_credentials WHERE credential_id=NEW.credential_id)>=16
	OR NEW.worker_id<>'*' AND NOT EXISTS (SELECT 1 FROM workers WHERE project_id=NEW.project_id AND id=NEW.worker_id)
	OR NOT EXISTS (SELECT 1 FROM credentials WHERE id=NEW.credential_id AND is_admin=0 AND revoked=0)
	BEGIN SELECT RAISE(ABORT, 'invalid connector binding'); END`,
	}
}

// ConnectorCredentialTableValid checks the current binding table during startup and backup admission.
func ConnectorCredentialTableValid(ctx context.Context, q projectHandleReader) (bool, error) {
	return exactTableWithoutExplicitIndexes(ctx, q, "connector_credentials", ConnectorCredentialSchemaSQL()[0])
}

func validateConnectorCredentialSchema(ctx context.Context, q projectHandleReader) error {
	const table = "connector_credentials"
	objects := ConnectorCredentialSchemaSQL()
	valid, err := ConnectorCredentialTableValid(ctx, q)
	if err != nil {
		return storageError(err)
	}
	if !valid {
		return Fail("schema_invalid", "The connector credential schema is missing or incompatible.", 500)
	}
	err = q.QueryRowContext(ctx, `SELECT COUNT(*)=2 AND COALESCE(SUM(CASE
		WHEN name='connector_binding_update' AND sql=? THEN 1
		WHEN name='connector_binding_insert' AND sql=? THEN 1
		ELSE 0 END),0)=2 FROM sqlite_schema WHERE type='trigger' AND tbl_name=?`,
		objects[1], objects[2], table).Scan(&valid)
	if err != nil {
		return storageError(err)
	}
	if !valid {
		return Fail("schema_invalid", "The connector credential guards are missing or incompatible.", 500)
	}
	return nil
}

// BindConnectorCredential is part of the native grant mutation. The new
// credential and grant must be inserted in the same write transaction.
func BindConnectorCredential(ctx context.Context, tx *sql.Tx, id, project, worker string) error {
	if worker != AllWorkers {
		if err := CheckActiveWorker(ctx, tx, project, worker); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO connector_credentials(credential_id,project_id,worker_id) VALUES(?,?,?)`, id, project, worker)
	return err
}

type ConnectorBinding struct {
	ProjectID         string
	WorkerID          string
	Workers           []string
	WorkersTruncated  bool
	wildcard          bool
	requireSoleWorker bool
	write             bool
	manage            bool
	identity          nativeBearerIdentity
}

// ErrConnectorWorkerSelectionRequired means an omitted acting worker can no
// longer be pinned to the sole worker in its selected project.
var ErrConnectorWorkerSelectionRequired = errors.New("connector requires an explicit acting worker")

// RequireSoleWorker keeps an implicit acting worker valid only while it is
// the sole eligible worker. It never selects a different worker or adds grants.
func (b ConnectorBinding) RequireSoleWorker() ConnectorBinding {
	b.requireSoleWorker = true
	return b
}

// AllowsUnlistedWorkerSelection permits an exact recheck outside the bounded
// discovery list. It does not confer authority on the selected worker.
func (b ConnectorBinding) AllowsUnlistedWorkerSelection() bool {
	return b.wildcard && b.WorkersTruncated
}

// ConnectorAccess contains only currently usable bindings. MultiProject is based
// on all retained bindings, so losing access cannot restore legacy routing.
type ConnectorAccess struct {
	Bindings         []ConnectorBinding
	MultiProject     bool
	MultiWorker      bool
	expectedIdentity string
}

// SameRoster compares the exact admitted project roster and permission pins.
func (access ConnectorAccess) SameRoster(other ConnectorAccess) bool {
	return access.expectedIdentity == other.expectedIdentity && access.MultiProject == other.MultiProject && access.MultiWorker == other.MultiWorker &&
		slices.EqualFunc(access.Bindings, other.Bindings, func(a, b ConnectorBinding) bool {
			return a.ProjectID == b.ProjectID && a.WorkerID == b.WorkerID &&
				a.write == b.write && a.manage == b.manage && a.wildcard == b.wildcard &&
				a.WorkersTruncated == b.WorkersTruncated && slices.Equal(a.Workers, b.Workers)
		})
}

// CurrentConnectorAccess reloads the canonical roster for the authenticated
// connector. An absent project in a successful result is not an auth error.
func (s *Store) CurrentConnectorAccess(ctx context.Context, token string) (ConnectorAccess, error) {
	return s.connectorAccess(ctx, token)
}

// ExpectedIdentity returns the request-local compare-only precondition for
// this admitted connector. It must never be returned in tool discovery.
func (a ConnectorAccess) ExpectedIdentity() string { return a.expectedIdentity }

type bearerCredential struct {
	id, principal string
	admin         bool
	connector     bool
}

func invalidBearer() error {
	return &Error{Code: "unauthorized", Message: "A valid bearer credential is required.", Status: http.StatusUnauthorized, bearerChallenge: true}
}

// retiredConnectorBindingRefusal keeps the public bearer challenge unchanged
// while letting an explicitly recoverable handler distinguish a retired
// binding from a revoked, missing or otherwise unusable credential.
type retiredConnectorBindingRefusal struct {
	error
	identity            nativeBearerIdentity
	projectID, workerID string
}

func (e *retiredConnectorBindingRefusal) Unwrap() error { return e.error }

// IsRetiredConnectorBindingRefusal only selects exact receipt recovery. It
// grants no permission; the recovery path must revalidate current authority.
func IsRetiredConnectorBindingRefusal(err error) bool {
	var refusal *retiredConnectorBindingRefusal
	return errors.As(err, &refusal)
}

func bearerToken(r *http.Request) (string, error) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", invalidBearer()
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", invalidBearer()
	}
	// RFC 6750 permits one or more ASCII spaces after the scheme.
	token = strings.TrimLeft(token, " ")
	if !validBearerToken(token) {
		return "", invalidBearer()
	}
	return token, nil
}

// validBearerToken validates a token after transport framing is removed.
func validBearerToken(token string) bool {
	return token != "" && len(token) <= 256 && !strings.ContainsAny(token, " \t\r\n")
}

func currentCredential(ctx context.Context, q querier, hash string) (bearerCredential, error) {
	var c bearerCredential
	condition, arguments := credentialMatch(hash)
	err := q.QueryRowContext(ctx, `SELECT c.id,c.principal_id,c.is_admin,
		EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=c.id)
		FROM credentials c WHERE `+condition+` AND c.revoked=0`, arguments...).Scan(&c.id, &c.principal, &c.admin, &c.connector)
	if errors.Is(err, sql.ErrNoRows) {
		return bearerCredential{}, invalidBearer()
	}
	if err != nil {
		return bearerCredential{}, storageError(err)
	}
	return c, nil
}

func currentConnectorAccess(ctx context.Context, q querier, c bearerCredential, project, worker string) (ConnectorBinding, error) {
	if c.admin || !c.connector || worker == "" {
		return ConnectorBinding{}, invalidBearer()
	}
	var binding ConnectorBinding
	var retired bool
	err := q.QueryRowContext(ctx, `SELECT b.project_id,w.id,g.can_write,g.can_manage,
		EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)
		FROM connector_credentials b JOIN grants g ON g.credential_id=b.credential_id AND g.project_id=b.project_id
		JOIN workers w ON w.project_id=b.project_id AND w.id=? AND (w.id=b.worker_id OR b.worker_id='*')
		JOIN credentials c ON c.id=g.credential_id AND c.revoked=0 AND c.is_admin=0
		WHERE b.credential_id=? AND b.project_id=? AND g.can_read=1`,
		worker, c.id, project).Scan(&binding.ProjectID, &binding.WorkerID, &binding.write, &binding.manage, &retired)
	if errors.Is(err, sql.ErrNoRows) {
		return ConnectorBinding{}, invalidBearer()
	}
	if err != nil {
		return ConnectorBinding{}, storageError(err)
	}
	if retired {
		return ConnectorBinding{}, &retiredConnectorBindingRefusal{error: invalidBearer()}
	}
	return binding, nil
}

// AuthenticateConnector derives all active bindings from a current dedicated
// bearer. Native handlers independently reauthorize that bearer for each tool.
func (s *Store) AuthenticateConnector(r *http.Request) (ConnectorAccess, string, error) {
	token, err := bearerToken(r)
	if err != nil {
		return ConnectorAccess{}, "", err
	}
	if strings.Contains(token, ",") {
		return ConnectorAccess{}, "", invalidBearer()
	}
	access, err := s.connectorAccess(r.Context(), token)
	if err != nil {
		return ConnectorAccess{}, "", err
	}
	return access, token, nil
}

// ReauthorizeConnector checks the original binding and its current access
// before returning a tool result to the authenticated caller.
func (s *Store) ReauthorizeConnector(ctx context.Context, token string, binding ConnectorBinding) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return storageError(err)
	}
	defer tx.Rollback()
	c, pin, err := resolveNativeBearer(ctx, tx, tokenHash(token), strings.HasPrefix(token, OAuthAccessPrefix))
	if err != nil {
		return err
	}
	if pin != binding.identity {
		return invalidBearer()
	}
	workers := []string{binding.WorkerID}
	if binding.WorkerID == "" {
		workers = binding.Workers
	}
	if len(workers) == 0 {
		return invalidBearer()
	}
	for _, worker := range workers {
		current, err := currentConnectorAccess(ctx, tx, c, binding.ProjectID, worker)
		if err != nil {
			return err
		}
		// A downgrade invalidates the originally admitted tool or discovery.
		if current.ProjectID != binding.ProjectID || current.WorkerID != worker || binding.write && !current.write || binding.manage && !current.manage {
			return invalidBearer()
		}
	}
	if binding.requireSoleWorker {
		if binding.WorkerID == "" {
			return invalidBearer()
		}
		var another bool
		// The selected worker and grant were checked in this same snapshot.
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM connector_credentials b
			JOIN workers w ON w.project_id=b.project_id AND (w.id=b.worker_id OR b.worker_id='*')
			WHERE b.credential_id=? AND b.project_id=? AND w.id<>?
			AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id))`,
			c.id, binding.ProjectID, binding.WorkerID).Scan(&another); err != nil {
			return storageError(err)
		}
		if another {
			return ErrConnectorWorkerSelectionRequired
		}
	}
	return nil
}

// ConnectorWorkerPage is a bounded discovery page, not an acting-worker grant.
type ConnectorWorkerPage struct {
	IDs        []string
	NextCursor string
}

// ConnectorWildcardWorkers checks the admitted retained wildcard and returns
// one current project page. The cursor is only a position and cannot select
// another project or substitute for resolving the current native bearer.
func (s *Store) ConnectorWildcardWorkers(ctx context.Context, token string, binding ConnectorBinding, cursor string) (ConnectorWorkerPage, error) {
	if !binding.wildcard || binding.ProjectID == "" {
		return ConnectorWorkerPage{}, invalidBearer()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ConnectorWorkerPage{}, storageError(err)
	}
	defer tx.Rollback()
	c, pin, err := resolveNativeBearer(ctx, tx, tokenHash(token), strings.HasPrefix(token, OAuthAccessPrefix))
	if err != nil {
		return ConnectorWorkerPage{}, err
	}
	if pin != binding.identity || c.admin || !c.connector {
		return ConnectorWorkerPage{}, invalidBearer()
	}

	// Keep this cursor identity distinct from the private native-transport pin.
	const purpose = "connector-projects/wildcard-workers/v1"
	mac := hmac.New(sha256.New, s.signingKey)
	framed, _ := json.Marshal([]string{purpose, s.instanceID, pin.credentialID, pin.principalID, pin.grantID})
	_, _ = mac.Write(framed)
	scope := Scope{PrincipalID: hex.EncodeToString(mac.Sum(nil)), ProjectID: binding.ProjectID}
	after, err := s.ParseCursor(scope, purpose, cursor)
	if err != nil {
		return ConnectorWorkerPage{}, err
	}
	if cursor != "" && after == "" {
		return ConnectorWorkerPage{}, CursorMismatch()
	}

	var write, manage bool
	err = tx.QueryRowContext(ctx, `SELECT g.can_write,g.can_manage FROM connector_credentials b
	JOIN grants g ON (g.credential_id,g.project_id)=(b.credential_id,b.project_id)
	WHERE b.credential_id=? AND b.project_id=? AND b.worker_id='*' AND g.can_read=1
	AND EXISTS(SELECT 1 FROM workers w WHERE w.project_id=b.project_id
	 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE (r.project_id,r.worker_id)=(w.project_id,w.id)))`, c.id, binding.ProjectID).Scan(&write, &manage)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (binding.write && !write || binding.manage && !manage) {
		return ConnectorWorkerPage{}, invalidBearer()
	}
	if err != nil {
		return ConnectorWorkerPage{}, storageError(err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT w.id FROM workers w WHERE w.project_id=? AND w.id>?
	AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE (r.project_id,r.worker_id)=(w.project_id,w.id))
	ORDER BY w.id LIMIT ?`, binding.ProjectID, after, maxActingWorkers+1)
	if err != nil {
		return ConnectorWorkerPage{}, storageError(err)
	}
	defer rows.Close()
	page := ConnectorWorkerPage{IDs: []string{}}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return ConnectorWorkerPage{}, storageError(err)
		}
		page.IDs = append(page.IDs, id)
	}
	if err := rows.Err(); err != nil {
		return ConnectorWorkerPage{}, storageError(err)
	}
	if len(page.IDs) > maxActingWorkers {
		page.IDs = page.IDs[:maxActingWorkers]
		page.NextCursor = s.Cursor(scope, purpose, page.IDs[len(page.IDs)-1])
	}
	return page, nil
}

func (s *Store) connectorAccess(ctx context.Context, token string) (ConnectorAccess, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ConnectorAccess{}, storageError(err)
	}
	defer tx.Rollback()
	c, pin, err := resolveNativeBearer(ctx, tx, tokenHash(token), strings.HasPrefix(token, OAuthAccessPrefix))
	if err != nil {
		return ConnectorAccess{}, err
	}
	if c.admin || !c.connector {
		return ConnectorAccess{}, invalidBearer()
	}
	return s.connectorAccessForIdentity(ctx, tx, c, pin)
}

func (s *Store) connectorAccessForIdentity(ctx context.Context, tx *sql.Tx, c bearerCredential, pin nativeBearerIdentity) (ConnectorAccess, error) {
	// Count distinct retained projects before filtering live grants. Retired
	// workers and revoked project grants cannot change the connector mode.
	rows, err := tx.QueryContext(ctx, `WITH available AS (
		SELECT b.project_id,w.id,g.can_write,g.can_manage,b.worker_id='*' AS wildcard,
		(SELECT count(DISTINCT all_bindings.project_id) FROM connector_credentials all_bindings WHERE all_bindings.credential_id=c.id) AS project_count,
		row_number() OVER (PARTITION BY b.project_id ORDER BY w.id) AS worker_order
		FROM credentials c JOIN connector_credentials b ON b.credential_id=c.id
		JOIN grants g ON g.credential_id=b.credential_id AND g.project_id=b.project_id
		JOIN workers w ON w.project_id=b.project_id AND (w.id=b.worker_id OR b.worker_id='*')
		WHERE c.id=? AND c.revoked=0 AND c.is_admin=0 AND g.can_read=1
		AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)
	) SELECT project_id,id,can_write,can_manage,wildcard,project_count FROM available
	WHERE worker_order<=? ORDER BY project_id,id LIMIT ?`, c.id, maxActingWorkers+1, MaxConnectorProjects*(maxActingWorkers+1)+1)
	if err != nil {
		return ConnectorAccess{}, storageError(err)
	}
	defer rows.Close()
	access := ConnectorAccess{expectedIdentity: s.connectorIdentity(pin)}
	for rows.Next() {
		var project, worker string
		var write, manage, wildcard bool
		var totalProjects int
		if err := rows.Scan(&project, &worker, &write, &manage, &wildcard, &totalProjects); err != nil {
			return ConnectorAccess{}, storageError(err)
		}
		if n := len(access.Bindings); n == 0 || access.Bindings[n-1].ProjectID != project {
			if n == MaxConnectorProjects || totalProjects > MaxConnectorProjects {
				return ConnectorAccess{}, invalidBearer()
			}
			access.Bindings = append(access.Bindings, ConnectorBinding{ProjectID: project, write: write, manage: manage, identity: pin, wildcard: wildcard})
		}
		binding := &access.Bindings[len(access.Bindings)-1]
		if len(binding.Workers) < maxActingWorkers {
			binding.Workers = append(binding.Workers, worker)
		} else {
			binding.WorkersTruncated = true
		}
		access.MultiProject = totalProjects > 1
	}
	if err := rows.Err(); err != nil {
		return ConnectorAccess{}, storageError(err)
	}
	if len(access.Bindings) == 0 {
		return ConnectorAccess{}, invalidBearer()
	}
	for i := range access.Bindings {
		binding := &access.Bindings[i]
		if len(binding.Workers) == 1 {
			binding.WorkerID = binding.Workers[0]
		} else {
			access.MultiWorker = true
		}
	}
	return access, nil
}
