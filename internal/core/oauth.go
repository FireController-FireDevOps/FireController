package core

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// OAuth for remote MCP issues ordinary worker-bound connector credentials. A
// consented grant owns one connector credential whose raw secret is never
// revealed; short-lived access tokens resolve to that credential, so every
// existing connector check, `fc credentials revoke` and audit event applies.

const (
	OAuthAccessPrefix  = "fco_at_"
	OAuthRefreshPrefix = "fco_rt_"
	OAuthAccessTTL     = time.Hour
	OAuthRefreshTTL    = 90 * 24 * time.Hour
	// A refresh retried after a lost response may reuse its predecessor briefly.
	oauthRefreshGrace = 2 * time.Minute
	oauthClientLimit  = 200
	oauthHashMarker   = "oauth:"
)

// credentialMatch selects the credential row c for a bearer digest.
func credentialMatch(hash string) (string, []any) {
	if digest, ok := strings.CutPrefix(hash, oauthHashMarker); ok {
		return `c.id=(SELECT g.credential_id FROM oauth_access_tokens a JOIN oauth_grants g ON g.id=a.grant_id
			WHERE a.token_sha256=? AND a.expires_at>? AND g.revoked=0)`, []any{digest, ReceiptTimestamp(time.Now())}
	}
	return "c.token_sha256=?", []any{hash}
}

func oauthSecret(prefix string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", Fail("internal_error", "Secure randomness is unavailable.", 500)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// OAuthClient is a dynamically registered client. Its name is self-asserted.
type OAuthClient struct {
	ID           string   `json:"client_id"`
	Name         string   `json:"client_name"`
	AuthMethod   string   `json:"token_endpoint_auth_method"`
	RedirectURIs []string `json:"redirect_uris"`
	CreatedAt    string   `json:"-"`
	secretHash   string
}

// OAuthPendingCodeLimit bounds the memory-only authorization code set and the
// corresponding client exclusions passed to registration reclamation.
const OAuthPendingCodeLimit = 256

// RegisterOAuthClient stores an already validated registration. At capacity,
// it reclaims clients with no usable grant or protected pending approval.
func (s *Store) RegisterOAuthClient(ctx context.Context, name, method string, redirects []string, protected ...string) (OAuthClient, string, error) {
	if len(protected) > OAuthPendingCodeLimit {
		return OAuthClient{}, "", Fail("overloaded", "Client registration is temporarily unavailable.", 503)
	}
	for _, id := range protected {
		if id == "" || len(id) > 128 {
			return OAuthClient{}, "", Fail("internal_error", "Client registration is unavailable.", 500)
		}
	}
	protectedJSON, err := json.Marshal(protected)
	if err != nil {
		return OAuthClient{}, "", err
	}
	id, err := oauthSecret("fcoc_")
	if err != nil {
		return OAuthClient{}, "", err
	}
	secret, digest := "", ""
	if method != "none" {
		if secret, err = oauthSecret("fco_cs_"); err != nil {
			return OAuthClient{}, "", err
		}
		digest = tokenHash(secret)
	}
	uris, err := json.Marshal(redirects)
	if err != nil {
		return OAuthClient{}, "", err
	}
	now := ReceiptTimestamp(time.Now())
	err = s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM oauth_clients`).Scan(&count); err != nil {
			return err
		}
		if count >= oauthClientLimit {
			if err := s.reclaimInactiveOAuthClients(ctx, tx, count-oauthClientLimit+1, string(protectedJSON)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO oauth_clients(client_id,secret_sha256,auth_method,client_name,redirect_uris_json,created_at) VALUES(?,?,?,?,?,?)`, id, digest, method, name, string(uris), now)
		return err
	})
	if err != nil {
		return OAuthClient{}, "", err
	}
	return OAuthClient{ID: id, Name: name, AuthMethod: method, RedirectURIs: redirects, CreatedAt: now}, secret, nil
}

// reclaimInactiveOAuthClients runs only at registration capacity. A live
// access token protects its client even after the refresh expiry. All grants
// on a candidate must be inactive; retirement preserves credential/event audit.
func (s *Store) reclaimInactiveOAuthClients(ctx context.Context, tx *sql.Tx, needed int, protectedClientsJSON string) error {
	now := ReceiptTimestamp(time.Now())
	rows, err := tx.QueryContext(ctx, `WITH protected(client_id) AS MATERIALIZED (
		SELECT g.client_id FROM oauth_grants g JOIN credentials c ON c.id=g.credential_id
			WHERE c.is_admin=1 OR (g.revoked=0 AND c.revoked=0 AND g.refresh_expires_at>?)
		UNION
		SELECT g.client_id FROM oauth_access_tokens a JOIN oauth_grants g ON g.id=a.grant_id
			JOIN credentials c ON c.id=g.credential_id
			WHERE a.expires_at>? AND g.revoked=0 AND c.revoked=0
		UNION
		SELECT value FROM json_each(?)
	) SELECT c.client_id FROM oauth_clients c
	WHERE NOT EXISTS(SELECT 1 FROM protected p WHERE p.client_id=c.client_id)
	ORDER BY c.created_at,c.client_id LIMIT ?`, now, now, protectedClientsJSON, needed)
	if err != nil {
		return err
	}
	var clients []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		clients = append(clients, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(clients) != needed {
		return Fail("overloaded", "Client registration is temporarily unavailable.", 503)
	}
	for _, id := range clients {
		// Revoke before deleting the OAuth records, including any stale access
		// tokens. Read a bounded batch before writing on the same connection.
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `SELECT id,credential_id FROM oauth_grants
				WHERE client_id=? ORDER BY id LIMIT 16`, id)
			if err != nil {
				return err
			}
			var grants [][2]string
			for rows.Next() {
				var g [2]string
				if err := rows.Scan(&g[0], &g[1]); err != nil {
					rows.Close()
					return err
				}
				grants = append(grants, g)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, g := range grants {
				if err := s.revokeOAuthGrant(ctx, tx, g[0], g[1], ""); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_grants WHERE id=? AND client_id=?`, g[0], id); err != nil {
					return err
				}
			}
			if len(grants) < 16 {
				break
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_clients WHERE client_id=?`, id); err != nil {
			return err
		}
	}
	return nil
}

// LookupOAuthClient reads one registered client; unknown IDs are not found.
func (s *Store) LookupOAuthClient(ctx context.Context, id string) (OAuthClient, error) {
	if len(id) > 128 {
		return OAuthClient{}, Fail("not_found", "The client is not registered.", 404)
	}
	var client OAuthClient
	var uris string
	err := s.db.QueryRowContext(ctx, `SELECT client_id,client_name,auth_method,redirect_uris_json,created_at,secret_sha256 FROM oauth_clients WHERE client_id=?`, id).
		Scan(&client.ID, &client.Name, &client.AuthMethod, &uris, &client.CreatedAt, &client.secretHash)
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthClient{}, Fail("not_found", "The client is not registered.", 404)
	}
	if err != nil {
		return OAuthClient{}, storageError(err)
	}
	if json.Unmarshal([]byte(uris), &client.RedirectURIs) != nil {
		return OAuthClient{}, Fail("internal_error", "The client registration is unreadable.", 500)
	}
	return client, nil
}

// CheckSecret compares a presented client secret in constant time.
func (c OAuthClient) CheckSecret(secret string) bool {
	if c.secretHash == "" || secret == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tokenHash(secret)), []byte(c.secretHash)) == 1
}

// OAuthWorker and OAuthProject describe what the signed-in browser may grant.
type OAuthWorker struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type OAuthProject struct {
	ID           string        `json:"id"`
	Handle       string        `json:"handle"`
	Name         string        `json:"name"`
	Workers      []OAuthWorker `json:"workers"`
	WorkerCursor string        `json:"worker_cursor,omitempty"`
}

// OAuthSelection is one consented project binding: the login may act as
// WorkerID and every AdditionalWorkerIDs worker, all equal. With several, each
// call names its acting worker.
type OAuthSelection struct {
	ProjectID           string   `json:"project_id"`
	WorkerID            string   `json:"worker_id"`
	AdditionalWorkerIDs []string `json:"additional_worker_ids,omitempty"`
	Write               bool     `json:"write"`
}

// OAuthApprover is the browser sign-in that consented. It retains only the
// credential digest, so issuance can recheck current authority.
type OAuthApprover struct {
	principal, credentialHash, sessionID string
}

func (a OAuthApprover) scope(s *Store, project string) Scope {
	return Scope{PrincipalID: a.principal, ProjectID: project, tokenHash: a.credentialHash, instanceID: s.instanceID}
}

// OAuthConsentProjects lists projects the browser sign-in manages: the login
// must hold a management ceiling and its credential current management grant.
func (s *Store) OAuthConsentProjects(r *http.Request) (OAuthApprover, []OAuthProject, error) {
	return s.oauthManagedProjects(r)
}

func oauthConsentProjectIDs(claims browserSessionClaims) ([]string, error) {
	grants, valid := browserProjectGrants(claims)
	if !valid {
		return nil, Fail("unauthorized", "A valid browser sign-in is required.", 401)
	}
	if len(grants) == 0 {
		grants = []browserProjectGrant{{id: claims.ProjectID, presentation: claims.CanEditPresentation}}
	}
	var ids []string
	for _, grant := range grants {
		if grant.presentation {
			ids = append(ids, grant.id)
		}
	}
	return ids, nil
}

func browserOAuthApprover(login BrowserLogin) OAuthApprover {
	return OAuthApprover{principal: login.scope.PrincipalID, credentialHash: login.claims.CredentialHash, sessionID: login.claims.SessionID}
}

// OAuthConsentContext is a confirmation witness, not authentication. It
// contains no raw login fields and is checked only after normal authentication.
func (s *Store) OAuthConsentContext(approver OAuthApprover, request string) string {
	mac := hmac.New(sha256.New, s.signingKey)
	fields, _ := json.Marshal([]string{"browser-oauth-consent/v1", s.instanceID,
		approver.principal, approver.credentialHash, approver.sessionID, request})
	_, _ = mac.Write(fields)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Store) OAuthConsentLogin(r *http.Request, request, expected string) (BrowserLogin, error) {
	login, err := s.CurrentBrowserLogin(r)
	if err != nil {
		return BrowserLogin{}, err
	}
	current := s.OAuthConsentContext(browserOAuthApprover(login), request)
	if len(expected) != len(current) || !hmac.Equal([]byte(expected), []byte(current)) {
		return BrowserLogin{}, Fail("oauth_consent_changed", "Your sign-in or connection request changed. Reload and review the request before deciding.", 409)
	}
	return login, nil
}

const oauthConsentWorkers = "oauth-consent-workers/v1"
const oauthAppWorkers = "oauth-app-workers/v1:"

func (s *Store) oauthManagedProjects(r *http.Request) (OAuthApprover, []OAuthProject, error) {
	login, err := s.CurrentBrowserLogin(r)
	if err != nil {
		return OAuthApprover{}, nil, err
	}
	approver := browserOAuthApprover(login)
	candidates, err := oauthConsentProjectIDs(login.claims)
	if err != nil {
		return OAuthApprover{}, nil, err
	}
	var projects []OAuthProject
	err = s.Read(r.Context(), login.scope, func(ctx context.Context, tx *sql.Tx) error {
		for _, id := range candidates {
			allowed, err := s.canManageOAuthAppProject(ctx, tx, approver, id)
			if err != nil {
				return err
			}
			if !allowed {
				continue
			}
			project := OAuthProject{ID: id}
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(h.handle,p.id),p.name FROM projects p LEFT JOIN project_handles h ON h.project_id=p.id WHERE p.id=?`, id).Scan(&project.Handle, &project.Name); err != nil {
				return storageError(err)
			}
			page, err := readOAuthWorkerPage(ctx, tx, id, oauthWorkerPosition{})
			if err != nil {
				return err
			}
			project.Workers = page.workers
			project.WorkerCursor = s.signOAuthWorkerPage(approver, id, oauthConsentWorkers, page.next)
			projects = append(projects, project)
		}
		return nil
	})
	if err != nil {
		return OAuthApprover{}, nil, err
	}
	return approver, projects, nil
}

// OAuthConsentApprover uses the already verified browser login and checks
// exact selected active workers in the authorized project snapshot. The option
// page is deliberately not the set of permitted choices.
func (s *Store) OAuthConsentApprover(ctx context.Context, login BrowserLogin, selections []OAuthSelection) (OAuthApprover, error) {
	approver := browserOAuthApprover(login)
	if selections == nil {
		return approver, nil
	}
	candidates, err := oauthConsentProjectIDs(login.claims)
	if err != nil {
		return OAuthApprover{}, err
	}
	invalid := Fail("validation_failed", "Select one to sixteen distinct projects, each with an active worker.", 400)
	if len(selections) == 0 || len(selections) > MaxConnectorProjects {
		return OAuthApprover{}, invalid
	}
	err = s.Read(ctx, login.scope, func(ctx context.Context, tx *sql.Tx) error {
		seen := map[string]bool{}
		for _, selection := range selections {
			id := selection.ProjectID
			if seen[id] || !slices.Contains(candidates, id) || len(selection.AdditionalWorkerIDs) >= MaxConnectorWorkers {
				return invalid
			}
			seen[id] = true
			allowed, err := s.canManageOAuthAppProject(ctx, tx, approver, id)
			if err != nil {
				return err
			}
			if !allowed {
				return invalid
			}
			if selection.WorkerID == AllWorkers {
				if len(selection.AdditionalWorkerIDs) != 0 {
					return invalid
				}
				continue
			}
			chosen := map[string]bool{}
			for _, worker := range append([]string{selection.WorkerID}, selection.AdditionalWorkerIDs...) {
				if worker == "" || worker == AllWorkers || chosen[worker] {
					return invalid
				}
				chosen[worker] = true
				if err := CheckActiveWorker(ctx, tx, id, worker); err != nil {
					var failure *Error
					if errors.As(err, &failure) && failure.Status < 500 {
						return invalid
					}
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return OAuthApprover{}, err
	}
	return approver, nil
}

// OAuthTokens is one issued access/refresh pair.
type OAuthTokens struct {
	Access, Refresh string
	ExpiresIn       int
}

const (
	oauthFamilyPrefix     = OAuthRefreshPrefix + "v1_"
	oauthGrantPrefix      = "oauth_grant_"
	oauthFamilyIDBytes    = 16
	oauthFamilyNonceBytes = 32
	oauthFamilyBodyBytes  = oauthFamilyIDBytes + oauthFamilyNonceBytes
)

func (s *Store) oauthFamilyMAC(client string, body []byte) []byte {
	mac := hmac.New(sha256.New, s.signingKey)
	for _, field := range [][]byte{[]byte("firecontroller/oauth-refresh-family/v1"), []byte(s.instanceID), []byte(client), body} {
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], uint32(len(field)))
		_, _ = mac.Write(size[:])
		_, _ = mac.Write(field)
	}
	return mac.Sum(nil)
}

func (s *Store) oauthFamilyToken(grant, client string, nonce []byte) (string, error) {
	id, ok := strings.CutPrefix(grant, oauthGrantPrefix)
	raw, err := hex.DecodeString(id)
	if !ok || err != nil || len(raw) != oauthFamilyIDBytes || len(nonce) != oauthFamilyNonceBytes || len(s.signingKey) != 32 || s.instanceID == "" {
		return "", Fail("internal_error", "The refresh token could not be issued.", 500)
	}
	body := append(raw, nonce...)
	return oauthFamilyPrefix + base64.RawURLEncoding.EncodeToString(append(body, s.oauthFamilyMAC(client, body)...)), nil
}

func isOAuthFamilyToken(token string) bool {
	// A legacy token can share the prefix characters but not this length.
	return strings.HasPrefix(token, oauthFamilyPrefix) &&
		len(token) == len(oauthFamilyPrefix)+base64.RawURLEncoding.EncodedLen(oauthFamilyBodyBytes+sha256.Size)
}

// The family reference is a revocation coordinate, never issuance authority.
func (s *Store) verifyOAuthFamilyToken(client, token string) (string, bool) {
	if !isOAuthFamilyToken(token) || len(s.signingKey) != 32 || s.instanceID == "" {
		return "", false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(token, oauthFamilyPrefix))
	if err != nil || len(raw) != oauthFamilyBodyBytes+sha256.Size ||
		!hmac.Equal(raw[oauthFamilyBodyBytes:], s.oauthFamilyMAC(client, raw[:oauthFamilyBodyBytes])) {
		return "", false
	}
	return oauthGrantPrefix + hex.EncodeToString(raw[:oauthFamilyIDBytes]), true
}

// insertOAuthAccess persists a digest checked in this transaction before any writes.
func insertOAuthAccess(ctx context.Context, tx *sql.Tx, grant, accessDigest string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_access_tokens WHERE expires_at<=?`, ReceiptTimestamp(now)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO oauth_access_tokens(token_sha256,grant_id,expires_at) VALUES(?,?,?)`, accessDigest, grant, ReceiptTimestamp(now.Add(OAuthAccessTTL)))
	return err
}

// IssueOAuthGrant mints the grant's connector credential and first token pair
// after rechecking the approver's current management authority per project.
type oauthGrantAdmissionFailure struct{ cause error }

func (e *oauthGrantAdmissionFailure) Error() string { return e.cause.Error() }
func (e *oauthGrantAdmissionFailure) Unwrap() error { return e.cause }

// OAuthGrantNotAdmitted reports proof that issuance never acquired the writer
// admission slot and therefore did not call BeginTx. No other failure permits retry.
func OAuthGrantNotAdmitted(err error) bool {
	var failure *oauthGrantAdmissionFailure
	return errors.As(err, &failure)
}

func (s *Store) IssueOAuthGrant(ctx context.Context, approver OAuthApprover, clientID string, selections []OAuthSelection) (OAuthTokens, error) {
	access, err := oauthSecret(OAuthAccessPrefix)
	if err != nil {
		return OAuthTokens{}, err
	}
	var nonce [oauthFamilyNonceBytes]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return OAuthTokens{}, Fail("internal_error", "Secure randomness is unavailable.", 500)
	}
	grant := NewID("oauth_grant")
	refresh, err := s.oauthFamilyToken(grant, clientID, nonce[:])
	if err != nil {
		return OAuthTokens{}, err
	}
	tokens := OAuthTokens{Access: access, Refresh: refresh}
	hidden, err := oauthSecret("fco_cc_")
	if err != nil {
		return OAuthTokens{}, err
	}
	now := time.Now()
	err = s.backgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, selection := range selections {
			if err := s.authorize(ctx, tx, approver.scope(s, selection.ProjectID), "admin"); err != nil {
				var failure *Error
				if errors.As(err, &failure) && (failure.Code == "forbidden" || failure.Code == "unauthorized" || failure.Code == "project_archived" || failure.Code == "not_found") {
					return Fail("access_denied", "The approving sign-in no longer manages a selected project.", 403)
				}
				return err
			}
		}
		hiddenDigest, accessDigest := tokenHash(hidden), tokenHash(tokens.Access)
		if hiddenDigest == accessDigest {
			return oauthCredentialDigestConflict()
		}
		if err := checkOAuthAccessDigestForIssue(ctx, tx, accessDigest); err != nil {
			return err
		}
		used, err := retainedOAuthAccessDigestExists(ctx, tx, hiddenDigest)
		if err != nil {
			return err
		}
		if used {
			return oauthCredentialDigestConflict()
		}
		id, principal := NewID("credential"), NewID("principal")
		if _, err := tx.ExecContext(ctx, `INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES(?,?,?,0,0)`, id, principal, hiddenDigest); err != nil {
			return err
		}
		for _, selection := range selections {
			if _, err := tx.ExecContext(ctx, `INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES(?,?,1,?,0)`, id, selection.ProjectID, selection.Write); err != nil {
				return err
			}
			if err := BindConnectorCredential(ctx, tx, id, selection.ProjectID, selection.WorkerID); err != nil {
				return err
			}
			for _, worker := range selection.AdditionalWorkerIDs {
				if err := BindConnectorCredential(ctx, tx, id, selection.ProjectID, worker); err != nil {
					return err
				}
			}
			permissions := []string{"read"}
			if selection.Write {
				permissions = append(permissions, "write")
			}
			event := map[string]any{"id": id, "principal_id": principal, "permissions": permissions, "connector_worker_id": selection.WorkerID, "connector_additional_worker_ids": selection.AdditionalWorkerIDs, "oauth_client_id": clientID}
			if err := AppendEvent(ctx, tx, approver.scope(s, selection.ProjectID), "credentials.granted", id, 1, event); err != nil {
				return err
			}
		}
		eligible, err := oauthGrantHasActiveWorker(ctx, tx, id)
		if err != nil {
			return err
		}
		if !eligible {
			return Fail("invalid_grant", "Select a project with an active worker covered by this connection.", 400)
		}
		stamp := ReceiptTimestamp(now)
		if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_grants(id,client_id,credential_id,refresh_sha256,previous_refresh_sha256,rotated_at,refresh_expires_at,created_at,last_used_at,revoked) VALUES(?,?,?,?,'',?,?,?,?,0)`,
			grant, clientID, id, tokenHash(tokens.Refresh), stamp, ReceiptTimestamp(now.Add(OAuthRefreshTTL)), stamp, stamp); err != nil {
			return err
		}
		return insertOAuthAccess(ctx, tx, grant, accessDigest, now)
	}, func(err error) error {
		return &oauthGrantAdmissionFailure{cause: err}
	})
	if err != nil {
		return OAuthTokens{}, err
	}
	// Use the same absolute deadline written by insertOAuthAccess, without
	// passing time spent waiting for issuance on to the client as lifetime.
	tokens.ExpiresIn = oauthAccessLifetimeSeconds(now.Add(OAuthAccessTTL), time.Now())
	return tokens, nil
}

// oauthGrantHasActiveWorker checks the bound credential, not just whether a
// selected project has workers. Wildcards can become active later, but an
// OAuth token pair must be usable somewhere in its selected scope now.
func oauthGrantHasActiveWorker(ctx context.Context, tx *sql.Tx, credential string) (bool, error) {
	var eligible bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM grants g JOIN connector_credentials b
			ON (b.project_id,b.credential_id)=(g.project_id,g.credential_id)
			JOIN workers w ON w.project_id=b.project_id AND (w.id=b.worker_id OR b.worker_id='*')
			WHERE g.credential_id=? AND g.can_read=1
			AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE (r.project_id,r.worker_id)=(w.project_id,w.id))
		)`, credential).Scan(&eligible)
	return eligible, err
}

var errOAuthGrant = Fail("invalid_grant", "The refresh token is invalid, expired or revoked.", 400)

// The durable instance key is used only via this purpose-specific subkey.
// Each field is length framed and distinct labels separate the two outputs.
func (s *Store) oauthRefreshSuccessor(grant, client, credential, predecessor, rotation string, legacy bool) (OAuthTokens, error) {
	key := hmac.New(sha256.New, s.signingKey)
	_, _ = key.Write([]byte("firecontroller/oauth-refresh-pair-key/v1"))
	subkey := key.Sum(nil)
	derive := func(label string) []byte {
		mac := hmac.New(sha256.New, subkey)
		for _, field := range []string{label, grant, client, credential, predecessor, rotation} {
			var size [4]byte
			binary.BigEndian.PutUint32(size[:], uint32(len(field)))
			_, _ = mac.Write(size[:])
			_, _ = mac.Write([]byte(field))
		}
		return mac.Sum(nil)
	}
	var refresh string
	if legacy {
		refresh = OAuthRefreshPrefix + base64.RawURLEncoding.EncodeToString(derive("refresh/v1"))
	} else {
		var err error
		refresh, err = s.oauthFamilyToken(grant, client, derive("refresh-family-nonce/v1"))
		if err != nil {
			return OAuthTokens{}, err
		}
	}
	return OAuthTokens{
		Access:    OAuthAccessPrefix + base64.RawURLEncoding.EncodeToString(derive("access/v1")),
		Refresh:   refresh,
		ExpiresIn: int(OAuthAccessTTL.Seconds()),
	}, nil
}

// RefreshOAuthGrant rotates the current token. A recognized immediate
// predecessor within the original grace window returns its same live pair
// without rotation or expiry extension. A recognized expired predecessor
// or verified older family token revokes the grant; unknown legacy tokens
// are refused.
func oauthAccessLifetimeSeconds(deadline, now time.Time) int {
	return max(0, min(int(OAuthAccessTTL/time.Second), int(deadline.Sub(now)/time.Second)))
}

func (s *Store) RefreshOAuthGrant(ctx context.Context, clientID, refresh string) (OAuthTokens, error) {
	if !strings.HasPrefix(refresh, OAuthRefreshPrefix) || len(refresh) > 128 || len(s.signingKey) != 32 {
		return OAuthTokens{}, errOAuthGrant
	}
	family, verified := s.verifyOAuthFamilyToken(clientID, refresh)
	if isOAuthFamilyToken(refresh) && !verified {
		return OAuthTokens{}, errOAuthGrant
	}
	var tokens OAuthTokens
	var accessDeadline time.Time
	digest := tokenHash(refresh)
	reused := false
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var grant, credential, current, previous, rotated, expires string
		err := tx.QueryRowContext(ctx, `SELECT g.id,g.credential_id,g.refresh_sha256,g.previous_refresh_sha256,g.rotated_at,g.refresh_expires_at
			FROM oauth_grants g JOIN oauth_clients oc ON oc.client_id=g.client_id JOIN credentials c ON c.id=g.credential_id
			WHERE g.client_id=? AND g.revoked=0 AND c.revoked=0 AND c.is_admin=0
			  AND ((?='' AND (g.refresh_sha256=? OR (g.previous_refresh_sha256=? AND g.previous_refresh_sha256<>''))) OR g.id=NULLIF(?,''))
			  AND EXISTS(SELECT 1 FROM grants pg JOIN connector_credentials b
			      ON (b.project_id,b.credential_id)=(pg.project_id,pg.credential_id)
			      WHERE pg.credential_id=c.id AND pg.can_read=1)`, clientID, family, digest, digest, family).
			Scan(&grant, &credential, &current, &previous, &rotated, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return errOAuthGrant
		}
		if err != nil {
			return err
		}
		now := time.Now()
		stamp := ReceiptTimestamp(now)
		if expires <= stamp {
			return errOAuthGrant
		}
		if current != digest && (previous != digest || rotated <= ReceiptTimestamp(now.Add(-oauthRefreshGrace))) {
			reused = true
			return s.revokeOAuthGrant(ctx, tx, grant, credential, "")
		}
		// Check eligibility in this same writer transaction before issuing or
		// recovering a pair, without altering independently verified replay handling.
		eligible, err := oauthGrantHasActiveWorker(ctx, tx, credential)
		if err != nil {
			return err
		}
		if !eligible {
			return errOAuthGrant
		}
		if current != digest {
			next, err := s.oauthRefreshSuccessor(grant, clientID, credential, refresh, rotated, false)
			if err != nil {
				return err
			}
			if !verified && subtle.ConstantTimeCompare([]byte(tokenHash(next.Refresh)), []byte(current)) != 1 {
				// Preserve a previously issued deterministic opaque pair in grace.
				next, err = s.oauthRefreshSuccessor(grant, clientID, credential, refresh, rotated, true)
				if err != nil {
					return err
				}
			}
			if subtle.ConstantTimeCompare([]byte(tokenHash(next.Refresh)), []byte(current)) != 1 {
				// A pair issued by an earlier implementation cannot be recovered.
				return errOAuthGrant
			}
			var accessExpiry string
			err = tx.QueryRowContext(ctx, `SELECT expires_at FROM oauth_access_tokens
				WHERE token_sha256=? AND grant_id=? AND expires_at>?`, tokenHash(next.Access), grant, stamp).Scan(&accessExpiry)
			if errors.Is(err, sql.ErrNoRows) {
				return errOAuthGrant
			}
			if err != nil {
				return err
			}
			expiration, err := time.Parse(time.RFC3339Nano, accessExpiry)
			if err != nil || !expiration.After(now) {
				return errOAuthGrant
			}
			accessDeadline = expiration
			tokens = next
			return nil
		}
		tokens, err = s.oauthRefreshSuccessor(grant, clientID, credential, refresh, stamp, false)
		if err != nil {
			return err
		}
		accessDigest := tokenHash(tokens.Access)
		if err := checkOAuthAccessDigestForIssue(ctx, tx, accessDigest); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE oauth_grants SET refresh_sha256=?,previous_refresh_sha256=?,rotated_at=?,refresh_expires_at=?,last_used_at=? WHERE id=?`,
			tokenHash(tokens.Refresh), current, stamp, ReceiptTimestamp(now.Add(OAuthRefreshTTL)), stamp, grant); err != nil {
			return err
		}
		accessDeadline = now.Add(OAuthAccessTTL)
		return insertOAuthAccess(ctx, tx, grant, accessDigest, now)
	})
	if err == nil && reused {
		err = errOAuthGrant
	}
	if err != nil {
		return OAuthTokens{}, err
	}
	tokens.ExpiresIn = oauthAccessLifetimeSeconds(accessDeadline, time.Now())
	return tokens, nil
}

// revokeOAuthGrant ends a grant, its tokens and its connector credential.
// Browser management supplies its actor; token/lifecycle revocation preserves
// the existing app attribution when there is no authenticated browser actor.
func (s *Store) revokeOAuthGrant(ctx context.Context, tx *sql.Tx, grant, credential, actor string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE oauth_grants SET revoked=1 WHERE id=?`, grant); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_access_tokens WHERE grant_id=?`, grant); err != nil {
		return err
	}
	var principal string
	var already bool
	if err := tx.QueryRowContext(ctx, `SELECT principal_id,revoked FROM credentials WHERE id=?`, credential).Scan(&principal, &already); err != nil {
		return err
	}
	if already {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE grants SET can_read=0,can_write=0,can_manage=0 WHERE credential_id=?`, credential); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE credentials SET revoked=1 WHERE id=?`, credential); err != nil {
		return err
	}
	if err := RetireLostConnectorEventSubscriptions(ctx, tx, credential, ""); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT project_id FROM connector_credentials WHERE credential_id=? ORDER BY project_id`, credential)
	if err != nil {
		return err
	}
	var projects []string
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			rows.Close()
			return err
		}
		projects = append(projects, project)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if actor == "" {
		actor = principal
	}
	for _, project := range projects {
		if err := AppendEvent(ctx, tx, Scope{ProjectID: project, PrincipalID: actor}, "credentials.revoked", credential, 1, map[string]string{"id": credential}); err != nil {
			return err
		}
	}
	return nil
}

// RevokeOAuthToken implements RFC 7009 for one client. A refresh token ends the
// whole grant; an access token ends only itself. Unknown tokens are ignored.
func (s *Store) RevokeOAuthToken(ctx context.Context, clientID, token string) error {
	if len(token) > 128 {
		return nil
	}
	family, verified := s.verifyOAuthFamilyToken(clientID, token)
	if isOAuthFamilyToken(token) && !verified {
		return nil
	}
	digest := tokenHash(token)
	return s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var grant, credential string
		err := tx.QueryRowContext(ctx, `SELECT id,credential_id FROM oauth_grants WHERE client_id=? AND ((?='' AND (refresh_sha256=? OR previous_refresh_sha256=?)) OR id=NULLIF(?,''))`, clientID, family, digest, digest, family).Scan(&grant, &credential)
		if err == nil {
			return s.revokeOAuthGrant(ctx, tx, grant, credential, "")
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if verified {
			return nil
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM oauth_access_tokens WHERE token_sha256=? AND grant_id IN(SELECT id FROM oauth_grants WHERE client_id=?)`, digest, clientID)
		return err
	})
}

// OAuthApp is one active consented grant as the Connected apps page shows it.
type OAuthApp struct {
	ID            string            `json:"id"`
	ClientName    string            `json:"client_name"`
	RedirectHost  string            `json:"redirect_host"`
	CreatedAt     string            `json:"created_at"`
	LastUsedAt    string            `json:"last_used_at"`
	Projects      []OAuthAppProject `json:"projects"`
	CanDisconnect bool              `json:"can_disconnect"`
	credential    string
}

type OAuthAppProject struct {
	ProjectID string `json:"project_id"`
	Handle    string `json:"handle"`
	Name      string `json:"name"`
	// AllWorkers means every active worker, including later ones; WorkerIDs
	// and WorkerNames then are empty.
	AllWorkers     bool     `json:"all_workers"`
	WorkerIDs      []string `json:"worker_ids"`
	WorkerNames    []string `json:"worker_names"`
	Access         string   `json:"access"`
	CanEditWorkers bool     `json:"can_edit_workers"`
}

func oauthRedirectHost(uris string) string {
	var list []string
	if json.Unmarshal([]byte(uris), &list) != nil || len(list) == 0 {
		return ""
	}
	u, err := url.Parse(list[0])
	if err != nil {
		return ""
	}
	if u.Host == "" {
		return u.Scheme + ":"
	}
	return u.Host
}

func oauthTime(stamp string) string {
	t, err := time.Parse("2006-01-02T15:04:05.000000000Z", stamp)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// oauthGrantProjectIDs reads both retained authorities. They must name the
// same nonempty set; even a grant with no live permissions is affected by
// whole-credential revocation and therefore cannot be omitted from this check.
func oauthGrantProjectIDs(ctx context.Context, tx *sql.Tx, credential string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,sum(bindings),sum(grants),sum(wildcards) FROM (
		SELECT project_id,count(*) AS bindings,0 AS grants,sum(worker_id='*') AS wildcards
		FROM connector_credentials WHERE credential_id=?1 GROUP BY project_id
		UNION ALL SELECT project_id,0,1,0 FROM grants WHERE credential_id=?1
	) GROUP BY project_id ORDER BY project_id LIMIT ?2`, credential, MaxConnectorProjects+1)
	if err != nil {
		return nil, storageError(err)
	}
	defer rows.Close()
	var projects []string
	for rows.Next() {
		var project string
		var bindings, grants, wildcards int
		if err := rows.Scan(&project, &bindings, &grants, &wildcards); err != nil {
			return nil, storageError(err)
		}
		if project == "" || bindings < 1 || bindings > MaxConnectorWorkers || grants != 1 ||
			wildcards != 0 && (wildcards != 1 || bindings != 1) || len(projects) == MaxConnectorProjects {
			return nil, unavailableOAuthApp()
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, storageError(err)
	}
	if len(projects) == 0 {
		return nil, unavailableOAuthApp()
	}
	return projects, nil
}

func unavailableOAuthApp() error {
	return Fail("not_found", "This connected app is unavailable.", 404)
}

func (s *Store) canManageOAuthAppProject(ctx context.Context, tx *sql.Tx, approver OAuthApprover, project string) (bool, error) {
	if err := s.authorize(ctx, tx, approver.scope(s, project), "admin"); err != nil {
		var failure *Error
		if errors.As(err, &failure) && failure.Status < 500 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Changing workers is a project mutation, unlike disconnecting the whole
// grant. Intersect the signed ceiling for that project with current authority.
func (s *Store) canEditOAuthAppWorkers(ctx context.Context, tx *sql.Tx, login BrowserLogin, approver OAuthApprover, project string) (bool, error) {
	if !browserLoginAllowsOAuthWorkerEdits(login.claims, project) {
		return false, nil
	}
	return s.canManageOAuthAppProject(ctx, tx, approver, project)
}

func browserLoginAllowsOAuthWorkerEdits(claims browserSessionClaims, project string) bool {
	if project == claims.ProjectID {
		return claims.AllowWrites && claims.CanEditPresentation
	}
	grants, valid := browserProjectGrants(claims)
	return valid && slices.ContainsFunc(grants, func(grant browserProjectGrant) bool {
		return grant.id == project && grant.writes && grant.presentation
	})
}

// A retained binding is not itself current read access. Keep the app
// projection for disconnect, but only live project grants can edit workers.
func (p OAuthAppProject) hasWorkerEditGrant() bool {
	return p.Access == "read" || p.Access == "write"
}

func readOAuthAppProject(ctx context.Context, tx *sql.Tx, credential, projectID string) (OAuthAppProject, error) {
	project := OAuthAppProject{ProjectID: projectID, WorkerIDs: []string{}, WorkerNames: []string{}}
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(h.handle,p.id),p.name,b.worker_id,COALESCE(w.name,b.worker_id),g.can_read,g.can_write
		FROM connector_credentials b JOIN grants g ON (g.credential_id,g.project_id)=(b.credential_id,b.project_id)
		JOIN projects p ON p.id=b.project_id LEFT JOIN project_handles h ON h.project_id=p.id
		LEFT JOIN workers w ON (w.project_id,w.id)=(b.project_id,b.worker_id)
		WHERE (b.credential_id,b.project_id)=(?,?) ORDER BY w.name,w.id`, credential, projectID)
	if err != nil {
		return project, storageError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var workerID, workerName string
		var read, write bool
		if err := rows.Scan(&project.Handle, &project.Name, &workerID, &workerName, &read, &write); err != nil {
			return project, storageError(err)
		}
		project.Access = "none"
		if read {
			project.Access = "read"
			if write {
				project.Access = "write"
			}
		}
		if workerID == AllWorkers {
			project.AllWorkers = true
		} else {
			project.WorkerIDs = append(project.WorkerIDs, workerID)
			project.WorkerNames = append(project.WorkerNames, workerName)
		}
	}
	if err := rows.Err(); err != nil {
		return project, storageError(err)
	}
	if project.Access == "" {
		return project, unavailableOAuthApp()
	}
	return project, nil
}

const oauthWorkerPageSize = 200

type oauthWorkerPosition struct{ Name, ID string }
type oauthWorkerPage struct {
	workers []OAuthWorker
	next    oauthWorkerPosition
}

type OAuthWorkersPage struct {
	Workers []OAuthWorker `json:"workers"`
	Cursor  string        `json:"cursor,omitempty"`
}

func readOAuthWorkerPage(ctx context.Context, tx *sql.Tx, project string, after oauthWorkerPosition) (oauthWorkerPage, error) {
	rows, err := tx.QueryContext(ctx, `SELECT w.id,w.name FROM workers w WHERE w.project_id=?1
		AND (?3='' OR (w.name,w.id)>(?2,?3))
		AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE (r.project_id,r.worker_id)=(w.project_id,w.id))
		ORDER BY w.name,w.id LIMIT ?4`, project, after.Name, after.ID, oauthWorkerPageSize+1)
	if err != nil {
		return oauthWorkerPage{}, storageError(err)
	}
	defer rows.Close()
	page := oauthWorkerPage{workers: []OAuthWorker{}}
	for rows.Next() {
		var worker OAuthWorker
		if err := rows.Scan(&worker.ID, &worker.Name); err != nil {
			return oauthWorkerPage{}, storageError(err)
		}
		page.workers = append(page.workers, worker)
	}
	if err := rows.Err(); err != nil {
		return oauthWorkerPage{}, storageError(err)
	}
	if len(page.workers) > oauthWorkerPageSize {
		page.workers = page.workers[:oauthWorkerPageSize]
		last := page.workers[oauthWorkerPageSize-1]
		page.next = oauthWorkerPosition{Name: last.Name, ID: last.ID}
	}
	return page, nil
}

func (s *Store) oauthWorkerPageScope(approver OAuthApprover, project string) Scope {
	mac := hmac.New(sha256.New, s.signingKey)
	framed, _ := json.Marshal([]string{"browser-oauth-worker-page/v1", approver.principal, approver.credentialHash})
	_, _ = mac.Write(framed)
	return Scope{PrincipalID: hex.EncodeToString(mac.Sum(nil)), ProjectID: project}
}

func (s *Store) signOAuthWorkerPage(approver OAuthApprover, project, purpose string, next oauthWorkerPosition) string {
	if next.ID == "" {
		return ""
	}
	raw, _ := json.Marshal(next)
	return s.Cursor(s.oauthWorkerPageScope(approver, project), purpose, string(raw))
}

// OAuthWorkerOptions handles both consent and an existing grant editor. Both
// are read-only and enforce their same, distinct live browser boundaries.
func (s *Store) OAuthWorkerOptions(r *http.Request, appID, project, cursor string) (OAuthWorkersPage, error) {
	login, err := s.CurrentBrowserLogin(r)
	if err != nil {
		return OAuthWorkersPage{}, err
	}
	return s.oauthWorkerOptions(r.Context(), login, appID, project, cursor)
}

func (s *Store) OAuthConsentWorkerOptions(r *http.Request, project, cursor, request, expected string) (OAuthWorkersPage, error) {
	login, err := s.OAuthConsentLogin(r, request, expected)
	if err != nil {
		return OAuthWorkersPage{}, err
	}
	return s.oauthWorkerOptions(r.Context(), login, "", project, cursor)
}

func (s *Store) oauthWorkerOptions(ctx context.Context, login BrowserLogin, appID, project, cursor string) (OAuthWorkersPage, error) {
	approver := browserOAuthApprover(login)
	purpose := oauthConsentWorkers
	if appID != "" {
		purpose = oauthAppWorkers + appID
	}
	raw, err := s.ParseCursor(s.oauthWorkerPageScope(approver, project), purpose, cursor)
	if err != nil {
		return OAuthWorkersPage{}, err
	}
	var after oauthWorkerPosition
	if cursor != "" && (json.Unmarshal([]byte(raw), &after) != nil || after.ID == "") {
		return OAuthWorkersPage{}, CursorMismatch()
	}
	var out OAuthWorkersPage
	err = s.Read(ctx, login.scope, func(ctx context.Context, tx *sql.Tx) error {
		if appID == "" {
			candidates, err := oauthConsentProjectIDs(login.claims)
			if err != nil {
				return err
			}
			if !slices.Contains(candidates, project) {
				return unavailableOAuthApp()
			}
			allowed, err := s.canManageOAuthAppProject(ctx, tx, approver, project)
			if err != nil {
				return err
			}
			if !allowed {
				return unavailableOAuthApp()
			}
		} else {
			allowed, err := s.canEditOAuthAppWorkers(ctx, tx, login, approver, project)
			if err != nil {
				return err
			}
			if !allowed {
				return unavailableOAuthApp()
			}
			credential, err := readActiveOAuthAppCredential(ctx, tx, appID)
			if err != nil {
				return err
			}
			projects, err := oauthGrantProjectIDs(ctx, tx, credential)
			if err != nil {
				return err
			}
			if !slices.Contains(projects, project) {
				return unavailableOAuthApp()
			}
			current, err := readOAuthAppProject(ctx, tx, credential, project)
			if err != nil {
				return err
			}
			if !current.hasWorkerEditGrant() {
				return unavailableOAuthApp()
			}
		}
		page, err := readOAuthWorkerPage(ctx, tx, project, after)
		if err != nil {
			return err
		}
		out = OAuthWorkersPage{Workers: page.workers, Cursor: s.signOAuthWorkerPage(approver, project, purpose, page.next)}
		return nil
	})
	return out, err
}

type OAuthAppsPage struct {
	Apps   []OAuthApp `json:"apps"`
	Cursor string     `json:"cursor,omitempty"`
}

// A grant remains connected while either token family can authorize work.
func oauthAppLiveSQL(param string) string {
	return `(g.refresh_expires_at>` + param + ` OR EXISTS(
		SELECT 1 FROM oauth_access_tokens a WHERE a.grant_id=g.id AND a.expires_at>` + param + `))`
}

// RetainedProjectWriterCredential checks the credential portion of a retained
// work binding. The caller must also check the bound worker in this transaction.
// OAuth token rotation preserves the credential while either family stays live.
func RetainedProjectWriterCredential(ctx context.Context, tx *sql.Tx, scope Scope) (bool, error) {
	installed, err := OAuthSchemaInstalled(ctx, tx)
	if err != nil {
		return false, err
	}
	const query = `SELECT EXISTS(SELECT 1 FROM credentials c
		LEFT JOIN connector_credentials b ON b.credential_id=c.id
		WHERE c.principal_id=?1 AND c.revoked=0
		AND (b.credential_id IS NULL OR (c.is_admin=0 AND b.project_id=?2 AND b.worker_id IN (?3,'*')))
		AND (c.is_admin=1 OR EXISTS(SELECT 1 FROM grants g WHERE g.credential_id=c.id AND g.project_id=?2 AND g.can_read=1 AND g.can_write=1))
		AND NOT EXISTS(SELECT 1 FROM project_archives WHERE project_id=?2)`
	args := []any{scope.PrincipalID, scope.ProjectID, scope.WorkerID}
	oauth := ""
	if installed {
		oauth = ` AND NOT EXISTS(SELECT 1 FROM oauth_grants g WHERE g.credential_id=c.id AND (g.revoked<>0 OR NOT ` + oauthAppLiveSQL("?4") + `))`
		args = append(args, ReceiptTimestamp(time.Now()))
	}
	var allowed bool
	err = tx.QueryRowContext(ctx, query+oauth+`)`, args...).Scan(&allowed)
	return allowed, err
}

// ListOAuthApps pages active visible grants and checks each complete retained
// binding set. Only currently managed projects have display details. Disconnect
// requires managing every affected project.
func (s *Store) ListOAuthApps(r *http.Request, cursor string, limit int) (OAuthAppsPage, error) {
	login, err := s.CurrentBrowserLogin(r)
	if err != nil {
		return OAuthAppsPage{}, err
	}
	approver := OAuthApprover{principal: login.scope.PrincipalID, credentialHash: login.claims.CredentialHash}
	if limit < 1 || limit > oauthClientLimit {
		return OAuthAppsPage{}, Fail("validation_failed", "Choose a page size from 1 to 200.", 400)
	}
	const projection = "oauth.connected-apps.v1"
	scope := Scope{PrincipalID: login.scope.PrincipalID}
	after, err := s.ParseCursor(scope, projection, cursor)
	if err != nil {
		return OAuthAppsPage{}, err
	}
	stamp, id := "", ""
	if cursor != "" {
		var valid bool
		stamp, id, valid = strings.Cut(after, " ")
		if !valid || oauthTime(stamp) == "" || id == "" {
			return OAuthAppsPage{}, CursorMismatch()
		}
	}
	page := OAuthAppsPage{Apps: []OAuthApp{}}
	err = s.Read(r.Context(), login.scope, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT g.id,c.client_name,c.redirect_uris_json,g.created_at,g.last_used_at,g.credential_id
			FROM oauth_grants g JOIN oauth_clients c ON c.client_id=g.client_id
			JOIN credentials cr ON cr.id=g.credential_id AND cr.revoked=0
			JOIN credentials manager ON manager.token_sha256=?1 AND manager.revoked=0
			WHERE g.revoked=0 AND `+oauthAppLiveSQL("?2")+`
			AND (?3='' OR g.created_at<?3 OR (g.created_at=?3 AND g.id>?4))
			AND NOT EXISTS(SELECT 1 FROM connector_credentials mb WHERE mb.credential_id=manager.id)
			AND EXISTS(
				SELECT 1 FROM connector_credentials b
				WHERE b.credential_id=g.credential_id
				AND (manager.is_admin=1 OR EXISTS(
					SELECT 1 FROM grants m WHERE (m.credential_id,m.project_id)=(manager.id,b.project_id)
					AND m.can_read=1 AND m.can_write=1 AND m.can_manage=1)))
			ORDER BY g.created_at DESC,g.id LIMIT ?5`, approver.credentialHash, ReceiptTimestamp(time.Now()), stamp, id, limit+1)
		if err != nil {
			return storageError(err)
		}
		var selected []OAuthApp
		for rows.Next() {
			var app OAuthApp
			var uris string
			if err := rows.Scan(&app.ID, &app.ClientName, &uris, &app.CreatedAt, &app.LastUsedAt, &app.credential); err != nil {
				rows.Close()
				return storageError(err)
			}
			app.RedirectHost = oauthRedirectHost(uris)
			selected = append(selected, app)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return storageError(err)
		}
		var rowCursor string
		cursorFor := func(app OAuthApp) string {
			return s.Cursor(scope, projection, app.CreatedAt+" "+app.ID)
		}
		if len(selected) > limit {
			rowCursor = cursorFor(selected[limit-1])
			selected = selected[:limit]
		}
		managed := map[string]bool{}
		editable := map[string]bool{}
		encodedAppsBytes := 0
		var lastIncludedCursor string
		for i, app := range selected {
			projects, err := oauthGrantProjectIDs(ctx, tx, app.credential)
			if err != nil {
				var failure *Error
				if errors.As(err, &failure) && failure.Code == "not_found" {
					continue
				}
				return err
			}
			visible, every := false, true
			for _, projectID := range projects {
				canManage, known := managed[projectID]
				if !known {
					if canManage, err = s.canManageExistingOAuthAppProject(ctx, tx, approver, projectID); err != nil {
						return err
					}
					managed[projectID] = canManage
					if canManage {
						editable[projectID], err = s.canEditOAuthAppWorkers(ctx, tx, login, approver, projectID)
						if err != nil {
							return err
						}
					}
				}
				every = every && canManage
				if !canManage {
					continue
				}
				project, err := readOAuthAppProject(ctx, tx, app.credential, projectID)
				if err != nil {
					return err
				}
				project.CanEditWorkers = editable[projectID] && project.hasWorkerEditGrant()
				app.Projects = append(app.Projects, project)
				visible = true
			}
			if visible {
				rawCursor := cursorFor(app)
				app.CanDisconnect = every
				app.CreatedAt, app.LastUsedAt = oauthTime(app.CreatedAt), oauthTime(app.LastUsedAt)
				encodedApp, err := json.Marshal(app)
				if err != nil {
					return Fail("internal_error", "The response could not be encoded.", 500)
				}
				nextBytes := encodedAppsBytes + len(encodedApp)
				if len(page.Apps) != 0 {
					nextBytes++ // comma between whole grants
				}
				// Reserve the exact envelope needed if the following grant
				// will not fit. All cursor keys encode fixed-format raw stamps
				// and bounded grant IDs, but use the actual encoded cursor.
				couldHaveMoreRows := i+1 < len(selected) || rowCursor != ""
				if !oauthAppsPageFits(nextBytes, rowCursor) || couldHaveMoreRows && !oauthAppsPageFits(nextBytes, rawCursor) {
					if len(page.Apps) == 0 {
						return Fail("response_too_large", "This connected app exceeds the service response ceiling.", 500)
					}
					page.Cursor = lastIncludedCursor
					return nil
				}
				page.Apps = append(page.Apps, app)
				encodedAppsBytes = nextBytes
				lastIncludedCursor = rawCursor
			}
		}
		page.Cursor = rowCursor
		return nil
	})
	if err != nil {
		return OAuthAppsPage{}, err
	}
	return page, nil
}

// oauthAppsPageFits counts the encoded response plus WriteJSON's newline.
func oauthAppsPageFits(appBytes int, cursor string) bool {
	envelope, _ := json.Marshal(OAuthAppsPage{Apps: []OAuthApp{}, Cursor: cursor})
	return len(envelope)+appBytes+1 <= 1<<20
}

func readActiveOAuthAppCredential(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	var credential string
	err := tx.QueryRowContext(ctx, `SELECT g.credential_id FROM oauth_grants g
		JOIN credentials c ON c.id=g.credential_id AND c.revoked=0
		WHERE g.id=?1 AND g.revoked=0 AND `+oauthAppLiveSQL("?2"), id, ReceiptTimestamp(time.Now())).Scan(&credential)
	if errors.Is(err, sql.ErrNoRows) {
		return "", unavailableOAuthApp()
	}
	if err != nil {
		return "", storageError(err)
	}
	return credential, nil
}

// DisconnectOAuthApp rechecks the complete grant inside the writer transaction;
// the bounded Connected Apps list is never a source of mutation authority.
func (s *Store) DisconnectOAuthApp(r *http.Request, id string) error {
	if err := BrowserSessionOrigin(r, true); err != nil {
		return err
	}
	login, err := s.CurrentBrowserLogin(r)
	if err != nil {
		return err
	}
	approver := OAuthApprover{principal: login.scope.PrincipalID, credentialHash: login.claims.CredentialHash}
	return s.BackgroundWrite(r.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if err := s.authorize(ctx, tx, login.scope, "read"); err != nil {
			return err
		}
		credential, err := readActiveOAuthAppCredential(ctx, tx, id)
		if err != nil {
			return err
		}
		projects, err := oauthGrantProjectIDs(ctx, tx, credential)
		if err != nil {
			return err
		}
		for _, project := range projects {
			allowed, err := s.canManageExistingOAuthAppProject(ctx, tx, approver, project)
			if err != nil {
				return err
			}
			if !allowed {
				return unavailableOAuthApp()
			}
		}
		return s.revokeOAuthGrant(ctx, tx, id, credential, approver.principal)
	})
}

// ChangeOAuthAppWorkers replaces which workers a connected app may act as in
// one project: every active worker including later ones (all), or the listed
// workers. The browser sign-in must manage that project. Other projects,
// permissions and tokens are unchanged. The original worker set must still
// match inside the same transaction before any binding is replaced.
func (s *Store) ChangeOAuthAppWorkers(r *http.Request, id, project string, all bool, expected, workers []string) error {
	_, err := s.ChangeOAuthAppWorkersResult(r, id, project, all, expected, workers)
	return err
}

// ChangeOAuthAppWorkersResult reports whether the committed selection changed.
func (s *Store) ChangeOAuthAppWorkersResult(r *http.Request, id, project string, all bool, expected, workers []string) (bool, error) {
	if err := BrowserSessionOrigin(r, true); err != nil {
		return false, err
	}
	login, err := s.CurrentBrowserLogin(r)
	if err != nil {
		return false, err
	}
	approver := OAuthApprover{principal: login.scope.PrincipalID, credentialHash: login.claims.CredentialHash}
	if len(expected) == 0 || len(expected) > MaxConnectorWorkers {
		return false, Fail("validation_failed", "Provide the worker selection originally loaded by this editor.", 400)
	}
	expected = slices.Clone(expected)
	slices.Sort(expected)
	for i, worker := range expected {
		if worker == AllWorkers && len(expected) != 1 ||
			i > 0 && expected[i-1] == worker ||
			worker != AllWorkers && ValidateRetainedWorkerID(worker) != nil {
			return false, Fail("validation_failed", "Provide the distinct worker IDs originally loaded by this editor.", 400)
		}
	}
	if all {
		workers = []string{AllWorkers}
	} else {
		if len(workers) == 0 || len(workers) > MaxConnectorWorkers {
			return false, Fail("validation_failed", "Choose all workers or one to sixteen workers.", 400)
		}
		seen := map[string]bool{}
		for _, worker := range workers {
			if worker == AllWorkers || worker == "" || seen[worker] {
				return false, Fail("validation_failed", "Choose distinct active workers of this project.", 400)
			}
			seen[worker] = true
		}
	}
	changed := false
	err = s.BackgroundWrite(r.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if err := s.authorize(ctx, tx, login.scope, "read"); err != nil {
			return err
		}
		allowed, err := s.canEditOAuthAppWorkers(ctx, tx, login, approver, project)
		if err != nil {
			return err
		}
		if !allowed {
			return unavailableOAuthApp()
		}
		credential, err := readActiveOAuthAppCredential(ctx, tx, id)
		if err != nil {
			return err
		}
		projects, err := oauthGrantProjectIDs(ctx, tx, credential)
		if err != nil {
			return err
		}
		if !slices.Contains(projects, project) {
			return unavailableOAuthApp()
		}
		current, err := readOAuthAppProject(ctx, tx, credential, project)
		if err != nil {
			return err
		}
		proposedChange, err := oauthAppWorkerSelectionChange(current, expected, workers)
		if err != nil || !proposedChange {
			return err
		}
		if !all {
			for _, worker := range workers {
				var active bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workers w WHERE w.project_id=? AND w.id=?
				AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE (r.project_id,r.worker_id)=(w.project_id,w.id)))`, project, worker).Scan(&active); err != nil {
					return storageError(err)
				}
				if !active {
					return Fail("validation_failed", "Choose distinct active workers of this project.", 400)
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM connector_credentials WHERE credential_id=? AND project_id=?`, credential, project); err != nil {
			return err
		}
		for _, worker := range workers {
			if err := BindConnectorCredential(ctx, tx, credential, project, worker); err != nil {
				return err
			}
		}
		if err := RetireLostConnectorEventSubscriptions(ctx, tx, credential, project); err != nil {
			return err
		}
		if err := AppendEvent(ctx, tx, approver.scope(s, project), "credentials.connector_workers_changed", credential, 1, map[string]any{"id": credential, "oauth_grant_id": id, "workers": workers}); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return err == nil && changed, err
}

func oauthAppWorkerSelectionChange(current OAuthAppProject, expected, requested []string) (bool, error) {
	if !current.hasWorkerEditGrant() {
		return false, unavailableOAuthApp()
	}
	currentIDs := slices.Clone(current.WorkerIDs)
	if current.AllWorkers {
		currentIDs = []string{AllWorkers}
	}
	slices.Sort(currentIDs)
	if !slices.Equal(expected, currentIDs) {
		return false, Fail("connector_workers_changed", "This app's workers changed. Review the current selection before editing again.", 409)
	}
	requested = slices.Clone(requested)
	slices.Sort(requested)
	return !slices.Equal(requested, currentIDs), nil
}
