package core

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ConnectorEventMaxAttempts is the first delivery plus four scheduled retries.
const ConnectorEventMaxAttempts = 5

// ConnectorEventPending is the durable nonsecret envelope for one exact
// subscription creation. Prior is the original cursor, not the last event ID.
type ConnectorEventPending struct {
	ID, Body       string
	Prior, Through int64
	Attempts       int
	NextAt         time.Time
}

const exactPendingSubscription = "id=? AND credential_id=? AND creation_id=?"

func readConnectorEventPending(ctx context.Context, q querier, key ConnectorEventKey) (ConnectorEventPending, bool, error) {
	var pending ConnectorEventPending
	var nextAt string
	err := q.QueryRowContext(ctx, `SELECT pending_id,pending_body,after_sequence,pending_through,pending_attempts,pending_next_at
		FROM connector_event_subscriptions WHERE `+exactPendingSubscription, key.ID, key.CredentialID, key.CreationID).Scan(
		&pending.ID, &pending.Body, &pending.Prior, &pending.Through, &pending.Attempts, &nextAt)
	if errors.Is(err, sql.ErrNoRows) {
		return pending, false, nil
	}
	if err != nil {
		return pending, false, storageError(err)
	}
	pending.NextAt, err = eventTime(nextAt)
	if err != nil {
		return pending, false, storageError(err)
	}
	return pending, true, nil
}

func (s *Store) ConnectorEventPending(ctx context.Context, key ConnectorEventKey) (ConnectorEventPending, bool, error) {
	return readConnectorEventPending(ctx, s.db, key)
}

// StageConnectorEventPending must commit before the caller attempts delivery.
func (s *Store) StageConnectorEventPending(ctx context.Context, key ConnectorEventKey, p ConnectorEventPending) (bool, error) {
	var matched int64
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE connector_event_subscriptions AS s
			SET pending_id=?,pending_body=?,pending_through=?
			WHERE `+exactPendingSubscription+` AND after_sequence=? AND pending_id='' AND `+connectorEventLiveRead,
			p.ID, p.Body, p.Through, key.ID, key.CredentialID, key.CreationID, p.Prior)
		if err != nil {
			return err
		}
		matched, err = r.RowsAffected()
		return err
	})
	return matched == 1 && err == nil, err
}

type ConnectorEventAttemptState uint8

const (
	ConnectorEventAttemptGone ConnectorEventAttemptState = iota
	ConnectorEventAttemptReady
	ConnectorEventAttemptPaused
	ConnectorEventAttemptExpired
	ConnectorEventAttemptWait
	ConnectorEventAttemptExhausted
)

// ReserveConnectorEventAttempt verifies current authority, expiry and pause in
// the same writer snapshot that reserves the attempt and its retry budget.
func (s *Store) ReserveConnectorEventAttempt(ctx context.Context, expected ConnectorEventSubscription, pending ConnectorEventPending, clock func() time.Time, retryDelays [ConnectorEventMaxAttempts - 1]time.Duration) (ConnectorEventSubscription, ConnectorEventAttemptState, time.Time, error) {
	var current ConnectorEventSubscription
	state := ConnectorEventAttemptGone
	var due time.Time
	key := expected.Key()
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var ok bool
		var err error
		current, ok, err = readConnectorEventSubscription(ctx, tx, key)
		if err != nil || !ok {
			return err
		}
		if current.PrincipalID != expected.PrincipalID {
			return ErrConnectorEventAccess
		}
		paused, err := connectorEventWorkerPaused(ctx, tx, current)
		if err != nil {
			return err
		}
		// The writer slot may have been queued. Only its own current time
		// can decide expiry or consume the persisted attempt budget.
		now := clock()
		if !current.ExpiresAt.IsZero() && !now.Before(current.ExpiresAt) {
			state = ConnectorEventAttemptExpired
			return nil
		}
		if paused {
			state = ConnectorEventAttemptPaused
			return nil
		}
		live, ok, err := readConnectorEventPending(ctx, tx, key)
		if err != nil || !ok {
			return err
		}
		if live.ID != pending.ID || live.Prior != pending.Prior || live.Through != pending.Through || live.Body != pending.Body || live.ID == "" {
			return nil
		}
		if live.NextAt.After(now) {
			state, due = ConnectorEventAttemptWait, live.NextAt
			return nil
		}
		if live.Attempts >= ConnectorEventMaxAttempts {
			state = ConnectorEventAttemptExhausted
			return nil
		}
		due = now
		if live.Attempts < len(retryDelays) {
			due = now.Add(retryDelays[live.Attempts])
		}
		_, err = tx.ExecContext(ctx, `UPDATE connector_event_subscriptions
			SET pending_attempts=pending_attempts+1,pending_next_at=?
			WHERE `+exactPendingSubscription+` AND pending_id=? AND after_sequence=?`,
			eventTimeText(due), key.ID, key.CredentialID, key.CreationID, live.ID, live.Prior)
		if err == nil {
			state = ConnectorEventAttemptReady
		}
		return err
	})
	return current, state, due, err
}

// SettleConnectorEventPending atomically commits its exact examined head and
// clears the pending record. A retry after commit is harmless.
func (s *Store) SettleConnectorEventPending(ctx context.Context, key ConnectorEventKey, p ConnectorEventPending) (bool, error) {
	var matched int64
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE connector_event_subscriptions AS s
			SET after_sequence=pending_through,updated_at=?,pending_id='',pending_body='',pending_through=0,pending_attempts=0,pending_next_at=''
			WHERE `+exactPendingSubscription+` AND pending_id=? AND after_sequence=? AND pending_through=? AND `+connectorEventLiveRead,
			eventTimeText(time.Now()), key.ID, key.CredentialID, key.CreationID, p.ID, p.Prior, p.Through)
		if err != nil {
			return err
		}
		matched, err = r.RowsAffected()
		return err
	})
	return matched == 1 && err == nil, err
}
