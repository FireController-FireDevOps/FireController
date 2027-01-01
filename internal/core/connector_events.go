package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Remote MCP event subscriptions let a hosted client (ChatGPT, a dot) be woken
// when one of its connector's workers gets attention. A subscription belongs to
// the connector credential, never to an access token, so OAuth token rotation
// keeps it. Every delivery rechecks that the credential may still act as the
// worker. See docs/remote-mcp.md#events.

const ConnectorEventsDomain = "connector_events"

func (s *Store) EnsureConnectorEventsSchema(ctx context.Context) error {
	return s.EnsureSchema(ctx, ConnectorEventsDomain)
}

const maxEventSubscriptionsPerCredential = 8

// ConnectorEventSubscription is one stored subscription. ExpiresAt zero means
// no expiry. After is the last project event sequence already delivered.
type ConnectorEventSubscription struct {
	ID, CredentialID, PrincipalID, ProjectID, WorkerID string
	CreationID                                         string
	Name, Arguments, CallbackURL                       string
	Secret, PreviousSecret                             string
	RotatedAt, ExpiresAt, LastReminderAt               time.Time
	After                                              int64
	DeliveryRevision                                   int64
}

// ConnectorEventKey identifies one stored creation, not just its public subscription ID.
type ConnectorEventKey struct{ CredentialID, ID, CreationID string }

func (sub ConnectorEventSubscription) Key() ConnectorEventKey {
	return ConnectorEventKey{CredentialID: sub.CredentialID, ID: sub.ID, CreationID: sub.CreationID}
}

// ConnectorEventTarget is the credential, project and worker an events
// request may subscribe for.
type ConnectorEventTarget struct {
	CredentialID, PrincipalID, ProjectID, WorkerID string
	identity                                       nativeBearerIdentity
}

// ConnectorEventTarget resolves a project reference and optional worker for
// the presented connector bearer. With several workers the worker is required.
func (s *Store) ConnectorEventTarget(ctx context.Context, token, expected, project, worker string) (ConnectorEventTarget, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ConnectorEventTarget{}, storageError(err)
	}
	defer tx.Rollback()
	credential, pin, err := resolveNativeBearer(ctx, tx, tokenHash(token), strings.HasPrefix(token, OAuthAccessPrefix))
	if err != nil {
		return ConnectorEventTarget{}, err
	}
	if !credential.connector || !s.matchesConnectorIdentity(pin, expected) {
		return ConnectorEventTarget{}, invalidBearer()
	}
	projectID, err := resolveProjectIDIn(ctx, tx, project, false)
	if err != nil {
		return ConnectorEventTarget{}, err
	}
	if worker == "" {
		access, err := s.connectorAccessForIdentity(ctx, tx, credential, pin)
		if err != nil {
			return ConnectorEventTarget{}, err
		}
		for _, binding := range access.Bindings {
			if binding.ProjectID == projectID {
				worker = binding.WorkerID
				if worker == "" {
					return ConnectorEventTarget{}, Fail("validation_failed", "This connector acts as several workers in that project; name worker_id.", http.StatusBadRequest)
				}
				break
			}
		}
	}
	_, err = currentConnectorAccess(ctx, tx, credential, projectID, worker)
	if err != nil {
		var failure *Error
		if errors.As(err, &failure) && failure.Status == http.StatusUnauthorized {
			return ConnectorEventTarget{}, Fail("forbidden", "The connector does not grant that project and worker.", http.StatusForbidden)
		}
		return ConnectorEventTarget{}, err
	}
	s.observeCredential(credential.id)
	return ConnectorEventTarget{CredentialID: credential.id, PrincipalID: credential.principal, ProjectID: projectID, WorkerID: worker, identity: pin}, nil
}

// recheckConnectorEventTarget preserves the admitted request identity after
// callback verification. Durable subscriptions do not retain this pin.
func recheckConnectorEventTarget(ctx context.Context, tx *sql.Tx, target ConnectorEventTarget) error {
	expected := target.identity
	if expected.digest == "" || expected.credentialID != target.CredentialID || expected.principalID != target.PrincipalID {
		return invalidBearer()
	}
	credential, current, err := resolveNativeBearer(ctx, tx, expected.digest, expected.checkOAuth)
	if err != nil {
		return err
	}
	if current != expected {
		return invalidBearer()
	}
	_, err = currentConnectorAccess(ctx, tx, credential, target.ProjectID, target.WorkerID)
	return err
}

func eventTime(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, value)
}

func eventTimeText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

const subscriptionColumns = `s.id,s.creation_id,s.credential_id,c.principal_id,s.project_id,s.worker_id,s.event_name,s.arguments_json,s.callback_url,s.secret,s.previous_secret,s.rotated_at,s.expires_at,s.after_sequence,s.delivery_revision,s.last_reminder_at`

func scanSubscription(row interface{ Scan(...any) error }) (ConnectorEventSubscription, error) {
	var sub ConnectorEventSubscription
	var rotated, expires, reminded string
	if err := row.Scan(&sub.ID, &sub.CreationID, &sub.CredentialID, &sub.PrincipalID, &sub.ProjectID, &sub.WorkerID, &sub.Name, &sub.Arguments, &sub.CallbackURL, &sub.Secret, &sub.PreviousSecret, &rotated, &expires, &sub.After, &sub.DeliveryRevision, &reminded); err != nil {
		return sub, err
	}
	var err error
	if sub.RotatedAt, err = eventTime(rotated); err != nil {
		return sub, err
	}
	if sub.ExpiresAt, err = eventTime(expires); err != nil {
		return sub, err
	}
	sub.LastReminderAt, err = eventTime(reminded)
	return sub, err
}

// CheckConnectorEventSubscriptionCapacity is an early read-only check before
// callback verification. It does not reserve capacity; Save rechecks new IDs
// under the writer.
func (s *Store) CheckConnectorEventSubscriptionCapacity(ctx context.Context, credentialID, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := checkConnectorEventSubscriptionCapacity(ctx, s.db, credentialID, id, time.Now())
	return err
}

type eventSubscriptionReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func checkConnectorEventSubscriptionCapacity(ctx context.Context, q eventSubscriptionReader, credentialID, id string, now time.Time) ([]ConnectorEventKey, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,creation_id,expires_at
		FROM connector_event_subscriptions WHERE credential_id=?`, credentialID)
	if err != nil {
		return nil, storageError(err)
	}
	defer rows.Close()
	var count int
	var matching bool
	var expired []ConnectorEventKey
	for rows.Next() {
		key := ConnectorEventKey{CredentialID: credentialID}
		var expires string
		if err := rows.Scan(&key.ID, &key.CreationID, &expires); err != nil {
			return nil, storageError(err)
		}
		end, err := eventTime(expires)
		if err != nil {
			return nil, storageError(err)
		}
		if !end.IsZero() && !now.Before(end) {
			expired = append(expired, key)
			continue
		}
		count++
		matching = matching || key.ID == id
	}
	if err := rows.Err(); err != nil {
		return nil, storageError(err)
	}
	if !matching && count >= maxEventSubscriptionsPerCredential {
		return nil, Fail("validation_failed", "This connector already has the maximum number of event subscriptions; unsubscribe one first.", http.StatusBadRequest)
	}
	return expired, nil
}

// ConnectorEventSaveWitness binds asynchronous callback verification to the
// exact existing subscription creation (or its absence) observed beforehand.
type ConnectorEventSaveWitness struct {
	id, credential, creation string
	expired                  bool
}

func (s *Store) InspectConnectorEventSave(ctx context.Context, target ConnectorEventTarget, id string) (ConnectorEventSaveWitness, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	witness := ConnectorEventSaveWitness{id: id, credential: target.CredentialID}
	var expiresAt string
	err := s.db.QueryRowContext(ctx, `SELECT creation_id,expires_at FROM connector_event_subscriptions
		WHERE id=? AND credential_id=? AND project_id=? AND worker_id=?`, id, target.CredentialID, target.ProjectID, target.WorkerID).Scan(&witness.creation, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return witness, nil
	}
	if err != nil {
		return ConnectorEventSaveWitness{}, storageError(err)
	}
	expiry, err := eventTime(expiresAt)
	if err != nil {
		return ConnectorEventSaveWitness{}, storageError(err)
	}
	witness.expired = !expiry.IsZero() && !time.Now().Before(expiry)
	return witness, nil
}

// SaveConnectorEventSubscription creates or refreshes a subscription. A new
// subscription starts at the project's current event head, so it never
// delivers history. An expired row is replaced as a new creation. An active
// refresh keeps the delivery position and stored reminder time. A changed secret
// keeps the old one for signing during rotation.
func (s *Store) SaveConnectorEventSubscription(ctx context.Context, sub ConnectorEventSubscription, target ConnectorEventTarget) (ConnectorEventSubscription, error) {
	witness, err := s.InspectConnectorEventSave(ctx, target, sub.ID)
	if err != nil {
		return ConnectorEventSubscription{}, err
	}
	return s.SaveVerifiedConnectorEventSubscription(ctx, sub, target, witness)
}

// SaveVerifiedConnectorEventSubscription rechecks access and the preliminary
// creation witness after the caller's potentially slow callback verification.
func (s *Store) SaveVerifiedConnectorEventSubscription(ctx context.Context, sub ConnectorEventSubscription, target ConnectorEventTarget, witness ConnectorEventSaveWitness) (ConnectorEventSubscription, error) {
	if witness.id != sub.ID || witness.credential != target.CredentialID {
		return ConnectorEventSubscription{}, invalidBearer()
	}
	if sub.CredentialID != target.CredentialID || sub.PrincipalID != target.PrincipalID || sub.ProjectID != target.ProjectID || sub.WorkerID != target.WorkerID {
		return ConnectorEventSubscription{}, invalidBearer()
	}
	var saved ConnectorEventSubscription
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := recheckConnectorEventTarget(ctx, tx, target); err != nil {
			return err
		}
		now := time.Now().UTC()
		current, err := scanSubscription(tx.QueryRowContext(ctx, `SELECT `+subscriptionColumns+` FROM connector_event_subscriptions s JOIN credentials c ON c.id=s.credential_id WHERE s.id=?`, sub.ID))
		missing := errors.Is(err, sql.ErrNoRows)
		if err != nil && !missing {
			return err
		}
		if !missing && (sub.CredentialID != current.CredentialID || sub.ProjectID != current.ProjectID || sub.WorkerID != current.WorkerID) {
			return ErrConnectorEventAccess
		}
		// Cleanup of an already-expired observed creation is equivalent
		// to replacing that same expired row here. A surviving replacement
		// or disappearance of a formerly live creation is still a conflict.
		if current.CreationID != witness.creation && !(missing && witness.expired) {
			return Fail("event_subscription_changed", "The webhook subscription changed during callback verification. Start a new subscribe request.", http.StatusConflict)
		}
		if !missing && !current.ExpiresAt.IsZero() && !now.Before(current.ExpiresAt) {
			// An expired subscription must not carry its old cursor or secret
			// into a new creation. Replacement is atomic with the new insert.
			if _, err := tx.ExecContext(ctx, `DELETE FROM connector_event_subscriptions WHERE id=? AND credential_id=? AND creation_id=?`, current.ID, current.CredentialID, current.CreationID); err != nil {
				return err
			}
			missing = true
		}
		if missing {
			expired, err := checkConnectorEventSubscriptionCapacity(ctx, tx, sub.CredentialID, sub.ID, now)
			if err != nil {
				return err
			}
			// Reclaim only already-expired creations owned by this credential.
			// The check and reclamation share the writer with the new insert.
			for _, key := range expired {
				if _, err := tx.ExecContext(ctx, `DELETE FROM connector_event_subscriptions WHERE id=? AND credential_id=? AND creation_id=?`, key.ID, key.CredentialID, key.CreationID); err != nil {
					return err
				}
			}
			if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(sequence),0) FROM events WHERE project_id=?", sub.ProjectID).Scan(&sub.After); err != nil {
				return err
			}
			sub.CreationID = NewID("evsub")
			sub.DeliveryRevision = 1
			sub.LastReminderAt = time.Time{}
			sub.PreviousSecret, sub.RotatedAt = "", now
			_, err = tx.ExecContext(ctx, `INSERT INTO connector_event_subscriptions(id,creation_id,credential_id,project_id,worker_id,event_name,arguments_json,callback_url,secret,previous_secret,rotated_at,expires_at,after_sequence,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				sub.ID, sub.CreationID, sub.CredentialID, sub.ProjectID, sub.WorkerID, sub.Name, sub.Arguments, sub.CallbackURL, sub.Secret, "", eventTimeText(now), eventTimeText(sub.ExpiresAt), sub.After, eventTimeText(now), eventTimeText(now))
			if err != nil {
				return err
			}
		} else {
			sub.CreationID, sub.After = current.CreationID, current.After
			sub.DeliveryRevision = current.DeliveryRevision + 1
			sub.LastReminderAt = current.LastReminderAt
			if err = applyConnectorEventSigningRefresh(&sub, current, now); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE connector_event_subscriptions SET secret=?,previous_secret=?,rotated_at=?,expires_at=?,updated_at=?,delivery_revision=?,arguments_json=? WHERE id=?`,
				sub.Secret, sub.PreviousSecret, eventTimeText(sub.RotatedAt), eventTimeText(sub.ExpiresAt), eventTimeText(now), sub.DeliveryRevision, sub.Arguments, sub.ID); err != nil {
				return err
			}
		}
		saved = sub
		return nil
	})
	return saved, err
}

// UnsubscribeConnectorEvent resolves the credential's saved target, not the
// current roster's default worker. Selection and exact deletion share a writer.
func (s *Store) UnsubscribeConnectorEvent(ctx context.Context, token, expected, project, worker, name, callback string) (ConnectorEventKey, error) {
	var removed ConnectorEventKey
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		credential, pin, err := resolveNativeBearer(ctx, tx, tokenHash(token), strings.HasPrefix(token, OAuthAccessPrefix))
		if err != nil {
			return err
		}
		if !credential.connector || !s.matchesConnectorIdentity(pin, expected) {
			return nil
		}
		projectID, err := resolveProjectIDIn(ctx, tx, project, false)
		if err != nil {
			return err
		}
		key, savedWorker, err := selectConnectorEventUnsubscribe(ctx, tx, credential.id, projectID, worker, name, callback)
		if err != nil || key.ID == "" {
			return err
		}
		if _, err = currentConnectorAccess(ctx, tx, credential, projectID, savedWorker); err != nil {
			return connectorEventUnsubscribeAccessError(err)
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM connector_event_subscriptions WHERE id=? AND credential_id=? AND creation_id=?`, key.ID, key.CredentialID, key.CreationID)
		if err != nil {
			return err
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if deleted != 1 {
			return Fail("storage_unavailable", "The subscription could not be removed; retry later.", http.StatusServiceUnavailable)
		}
		removed = key
		return nil
	})
	if err != nil {
		return ConnectorEventKey{}, err
	}
	return removed, nil
}

// Lost connector authority remains an idempotent no-op; storage uncertainty
// must propagate so the caller can retry rather than assume cancellation.
func connectorEventUnsubscribeAccessError(err error) error {
	var failure *Error
	if errors.As(err, &failure) && (failure.Status == http.StatusUnauthorized || failure.Status == http.StatusForbidden) {
		return nil
	}
	return err
}

func selectConnectorEventUnsubscribe(ctx context.Context, tx *sql.Tx, credential, project, worker, name, callback string) (ConnectorEventKey, string, error) {
	query := `SELECT id,creation_id,worker_id,expires_at FROM connector_event_subscriptions
 WHERE credential_id=? AND project_id=? AND event_name=? AND callback_url=?`
	args := []any{credential, project, name, callback}
	if worker != "" {
		query += " AND worker_id=?"
		args = append(args, worker)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return ConnectorEventKey{}, "", err
	}
	defer rows.Close()
	now := time.Now()
	var key ConnectorEventKey
	var savedWorker string
	for rows.Next() {
		candidate := ConnectorEventKey{CredentialID: credential}
		var matchWorker, expires string
		if err := rows.Scan(&candidate.ID, &candidate.CreationID, &matchWorker, &expires); err != nil {
			return ConnectorEventKey{}, "", err
		}
		end, err := eventTime(expires)
		if err != nil {
			return ConnectorEventKey{}, "", storageError(err)
		}
		if !end.IsZero() && !now.Before(end) {
			continue
		}
		if key.ID != "" {
			if worker == "" {
				return ConnectorEventKey{}, "", Fail("validation_failed", "This subscription matches several workers; name worker_id.", http.StatusBadRequest)
			}
			return ConnectorEventKey{}, "", Fail("storage_unavailable", "The subscription could not be resolved; retry later.", http.StatusServiceUnavailable)
		}
		key, savedWorker = candidate, matchWorker
	}
	return key, savedWorker, rows.Err()
}

// DeleteConnectorEventSubscriptionForTarget authorizes and removes an
// explicit unsubscribe in the same transaction.
func (s *Store) DeleteConnectorEventSubscriptionForTarget(ctx context.Context, target ConnectorEventTarget, id string) error {
	return s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := recheckConnectorEventTarget(ctx, tx, target); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM connector_event_subscriptions WHERE id=? AND credential_id=? AND project_id=? AND worker_id=?", id, target.CredentialID, target.ProjectID, target.WorkerID)
		return err
	})
}

// DeleteConnectorEventSubscription removes a subscription owned by the
// credential. Removing an absent subscription succeeds.
func (s *Store) DeleteConnectorEventSubscription(ctx context.Context, credentialID, id string) error {
	return s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM connector_event_subscriptions WHERE id=? AND credential_id=?`, id, credentialID)
		return err
	})
}

// ConnectorEventSubscriptions lists every stored subscription.
func (s *Store) ConnectorEventSubscriptions(ctx context.Context) ([]ConnectorEventSubscription, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+subscriptionColumns+` FROM connector_event_subscriptions s JOIN credentials c ON c.id=s.credential_id ORDER BY s.id`)
	if err != nil {
		return nil, storageError(err)
	}
	defer rows.Close()
	var result []ConnectorEventSubscription
	for rows.Next() {
		sub, err := scanSubscription(rows)
		if err != nil {
			return nil, storageError(err)
		}
		result = append(result, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, storageError(err)
	}
	return result, nil
}

const exactSubscription = "s.id=? AND s.credential_id=? AND s.creation_id=?"

func readConnectorEventSubscription(ctx context.Context, q querier, key ConnectorEventKey) (ConnectorEventSubscription, bool, error) {
	sub, err := scanSubscription(q.QueryRowContext(ctx, `SELECT `+subscriptionColumns+` FROM connector_event_subscriptions s JOIN credentials c ON c.id=s.credential_id WHERE `+exactSubscription, key.ID, key.CredentialID, key.CreationID))
	if errors.Is(err, sql.ErrNoRows) {
		return sub, false, nil
	}
	if err != nil {
		return sub, false, storageError(err)
	}
	return sub, true, nil
}

func (s *Store) ConnectorEventSubscription(ctx context.Context, key ConnectorEventKey) (ConnectorEventSubscription, bool, error) {
	return readConnectorEventSubscription(ctx, s.db, key)
}

// ConnectorEventDelivery checks exact creation, current authorization and pause
// in one read snapshot before a delivery attempt.
func (s *Store) ConnectorEventDelivery(ctx context.Context, expected ConnectorEventSubscription) (ConnectorEventSubscription, bool, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ConnectorEventSubscription{}, false, false, storageError(err)
	}
	defer tx.Rollback()
	current, ok, err := readConnectorEventSubscription(ctx, tx, expected.Key())
	if err != nil || !ok {
		return current, ok, false, err
	}
	if current.PrincipalID != expected.PrincipalID {
		return current, true, false, ErrConnectorEventAccess
	}
	paused, err := connectorEventWorkerPaused(ctx, tx, current)
	return current, true, paused, err
}

type ConnectorEventDropReason uint8

const (
	ConnectorEventExpired ConnectorEventDropReason = iota + 1
	ConnectorEventAccessLost
)

// DropConnectorEventSubscription applies a dispatcher decision only to the same
// creation. Expiry and access loss are rechecked in the deleting transaction.
func (s *Store) DropConnectorEventSubscription(ctx context.Context, key ConnectorEventKey, reason ConnectorEventDropReason, now time.Time) (bool, error) {
	gone := false
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		sub, ok, err := readConnectorEventSubscription(ctx, tx, key)
		if err != nil {
			return err
		}
		if !ok {
			gone = true
			return nil
		}
		switch reason {
		case ConnectorEventExpired:
			if sub.ExpiresAt.IsZero() || now.Before(sub.ExpiresAt) {
				return nil
			}
		case ConnectorEventAccessLost:
			_, err := connectorEventWorkerPaused(ctx, tx, sub)
			if !errors.Is(err, ErrConnectorEventAccess) {
				return err
			}
		default:
			return errors.New("unknown connector event drop reason")
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM connector_event_subscriptions WHERE id=? AND credential_id=? AND creation_id=?`, key.ID, key.CredentialID, key.CreationID)
		gone = err == nil
		return err
	})
	return gone && err == nil, err
}

// DropConnectorEventDelivery applies receiver disposal only to the exact
// refresh revision used for this attempt. It never deletes a renewed row.
func (s *Store) DropConnectorEventDelivery(ctx context.Context, attempted ConnectorEventSubscription) (bool, error) {
	key := attempted.Key()
	var matched int64
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `DELETE FROM connector_event_subscriptions WHERE id=? AND credential_id=? AND creation_id=? AND delivery_revision=?`, key.ID, key.CredentialID, key.CreationID, attempted.DeliveryRevision)
		if err != nil {
			return err
		}
		matched, err = r.RowsAffected()
		return err
	})
	return matched == 1 && err == nil, err
}

// ErrConnectorEventAdvanceExpired is a terminal cursor result for this
// iteration, not a storage retry. The dispatcher rechecks expiry before cleanup.
var ErrConnectorEventAdvanceExpired = errors.New("connector event cursor creation expired")

// AdvanceConnectorEventSubscription commits progress on one live creation.
// Pending delivery defers cursor movement without stopping the dispatcher;
// expiry is reported separately from an absent or no-longer-authorized creation.
func (s *Store) AdvanceConnectorEventSubscription(ctx context.Context, key ConnectorEventKey, after int64) (bool, error) {
	var live, expired bool
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var expiration string
		var pending bool
		err := tx.QueryRowContext(ctx, `SELECT s.expires_at,s.pending_id<>'' FROM connector_event_subscriptions AS s
			WHERE `+exactSubscription+` AND `+connectorEventLiveRead,
			key.ID, key.CredentialID, key.CreationID).Scan(&expiration, &pending)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		expiresAt, err := eventTime(expiration)
		if err != nil {
			return storageError(err)
		}
		now := time.Now()
		if !expiresAt.IsZero() && !now.Before(expiresAt) {
			expired = true
			return nil
		}
		if pending {
			live = true
			return nil
		}
		result, err := tx.ExecContext(ctx, `UPDATE connector_event_subscriptions AS s
			SET after_sequence=max(after_sequence,?),updated_at=? WHERE `+exactSubscription+` AND pending_id='' AND `+connectorEventLiveRead,
			after, eventTimeText(now), key.ID, key.CredentialID, key.CreationID)
		if err != nil {
			return err
		}
		matched, err := result.RowsAffected()
		live = matched == 1
		return err
	})
	if err == nil && expired {
		return false, ErrConnectorEventAdvanceExpired
	}
	return live && err == nil, err
}

// ErrConnectorEventAccess means the subscription's credential can no longer
// act as its worker; the subscription should be dropped.
var ErrConnectorEventAccess = errors.New("connector event access revoked")

// ErrConnectorEventCreationGone means an observed creation no longer exists.
var ErrConnectorEventCreationGone = errors.New("connector event creation gone")

// ConnectorAttention is one wake-worthy event for a subscribed worker: a new
// message or a job of theirs becoming ready to start.
type ConnectorAttention struct {
	Sequence  int64
	Kind      string // "message" or "job_ready"
	ID        string
	Sender    string
	CreatedAt string
}

// ConnectorEventWorkerPaused reads current authorization and pause state for
// this stored credential/principal/project/worker tuple, without reading events.
// It does not confirm that the subscription row is still current or unexpired.
func (s *Store) ConnectorEventWorkerPaused(ctx context.Context, sub ConnectorEventSubscription) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, storageError(err)
	}
	defer tx.Rollback()
	return connectorEventWorkerPaused(ctx, tx, sub)
}

func connectorEventWorkerPaused(ctx context.Context, q querier, sub ConnectorEventSubscription) (bool, error) {
	var c bearerCredential
	err := q.QueryRowContext(ctx, `SELECT c.id,c.principal_id,c.is_admin,EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=c.id) FROM credentials c WHERE c.id=? AND c.revoked=0`, sub.CredentialID).Scan(&c.id, &c.principal, &c.admin, &c.connector)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrConnectorEventAccess
	}
	if err != nil {
		return false, storageError(err)
	}
	if c.principal != sub.PrincipalID {
		return false, ErrConnectorEventAccess
	}
	_, err = currentConnectorAccess(ctx, q, c, sub.ProjectID, sub.WorkerID)
	if err != nil {
		var failure *Error
		if errors.As(err, &failure) && failure.Status == http.StatusUnauthorized {
			return false, ErrConnectorEventAccess
		}
		return false, err
	}
	var paused int
	switch err := q.QueryRowContext(ctx, `SELECT paused FROM worker_pause_state WHERE project_id=? AND worker_id=?`, sub.ProjectID, sub.WorkerID).Scan(&paused); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, storageError(err)
	default:
		return paused == 1, nil
	}
}

// A recipient poll inspects at most this many project sequence entries even
// when no attention rows belong to this worker.
const connectorEventScanWindow = 512

// ConnectorWorkerAttention returns up to limit attention events after the
// subscription's position, and the newest sequence examined. It rechecks the
// credential's access in the same read and reports whether the worker is paused.
func (s *Store) ConnectorWorkerAttention(ctx context.Context, sub ConnectorEventSubscription, limit int) (items []ConnectorAttention, head int64, paused bool, err error) {
	items, head, _, paused, err = s.ConnectorWorkerAttentionWithLatest(ctx, sub, limit)
	return
}

// ConnectorWorkerAttentionWithLatest also reports the newest eligible sequence
// in the bounded scan window for quiet timing. It does not advance the page head.
func (s *Store) ConnectorWorkerAttentionWithLatest(ctx context.Context, sub ConnectorEventSubscription, limit int) (items []ConnectorAttention, head, latest int64, paused bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, 0, false, storageError(err)
	}
	defer tx.Rollback()
	current, ok, err := readConnectorEventSubscription(ctx, tx, sub.Key())
	if err != nil {
		return nil, 0, 0, false, err
	}
	if !ok {
		return nil, 0, 0, false, ErrConnectorEventCreationGone
	}
	if current.PrincipalID != sub.PrincipalID {
		return nil, 0, 0, false, ErrConnectorEventAccess
	}
	sub = current
	paused, err = connectorEventWorkerPaused(ctx, tx, sub)
	if err != nil {
		return nil, 0, 0, false, err
	}
	if limit <= 0 {
		return nil, sub.After, 0, paused, nil
	}
	var windowEnd int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(sequence),?) FROM (
		SELECT sequence FROM events INDEXED BY events_project_sequence
		WHERE project_id=? AND sequence>? ORDER BY sequence LIMIT ?)`,
		sub.After, sub.ProjectID, sub.After, connectorEventScanWindow).Scan(&windowEnd); err != nil {
		return nil, 0, 0, false, storageError(err)
	}
	if windowEnd == sub.After {
		return nil, sub.After, 0, paused, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT sequence,event_type,resource_id,payload_json,created_at
		FROM events INDEXED BY events_project_sequence
		WHERE project_id=? AND sequence>? AND sequence<=?
		  AND event_type IN ('message.sent','job.ready')
		  AND json_extract(payload_json,'$.recipient_worker_id')=?
		ORDER BY sequence LIMIT ?`, sub.ProjectID, sub.After, windowEnd, sub.WorkerID, limit)
	if err != nil {
		return nil, 0, 0, false, storageError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var item ConnectorAttention
		var kind, payload string
		if err := rows.Scan(&item.Sequence, &kind, &item.ID, &payload, &item.CreatedAt); err != nil {
			return nil, 0, 0, false, storageError(err)
		}
		item.Kind = "message"
		if kind == "job.ready" {
			item.Kind = "job_ready"
		}
		var sender struct {
			Worker string `json:"sender_worker_id"`
		}
		if json.Unmarshal([]byte(payload), &sender) == nil {
			item.Sender = sender.Worker
		}
		items = append(items, item)
		if item.Kind != "message" || item.Sender != sub.WorkerID {
			latest = item.Sequence
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, false, storageError(err)
	}
	head = windowEnd
	if len(items) == limit {
		// Unreturned matches may remain within the inspected range.
		head = items[len(items)-1].Sequence
		if windowEnd > head {
			// Look ahead within the same bounded snapshot for timing only. The
			// cursor still stops at the last row examined for delivery.
			err := tx.QueryRowContext(ctx, `SELECT coalesce((
				SELECT sequence FROM events INDEXED BY events_project_sequence
				WHERE project_id=? AND sequence>? AND sequence<=?
				  AND event_type IN ('message.sent','job.ready')
				  AND json_extract(payload_json,'$.recipient_worker_id')=?
				  AND (event_type='job.ready' OR coalesce(json_extract(payload_json,'$.sender_worker_id'),'')<>?)
				ORDER BY sequence DESC LIMIT 1),?)`,
				sub.ProjectID, head, windowEnd, sub.WorkerID, sub.WorkerID, latest).Scan(&latest)
			if err != nil {
				return nil, 0, 0, false, storageError(err)
			}
		}
	}
	return items, max(head, sub.After), latest, paused, nil
}

// WatchConnectorWorker returns a coalesced hint channel that fires after any
// commit that may give the worker attention, and a release function.
func (s *Store) WatchConnectorWorker(principal, project, worker string) (<-chan struct{}, func(), error) {
	scope := Scope{PrincipalID: principal, ProjectID: project, WorkerID: worker}
	waiter, release, err := s.addEventWaiterWithQuota(scope, connectorNotificationTopic(scope), true)
	if err != nil {
		return nil, nil, err
	}
	return waiter.ready, release, nil
}
