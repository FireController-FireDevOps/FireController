package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type NamedCIWatchCandidate struct {
	id, project, worker, credential, expires string
	ReaderPin                                NamedCIWatchReaderPin
	Identity                                 cimodel.NamedWatchIdentity
}

type NamedCIWatchCursor struct{ expiry, id string }

// NextNamedCIWatch advances past unqualified rows; they cannot starve later watches.
func (s *Store) NextNamedCIWatch(ctx context.Context, cursor NamedCIWatchCursor) (NamedCIWatchCandidate, NamedCIWatchCursor, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return NamedCIWatchCandidate{}, cursor, storageError(err)
	}
	defer tx.Rollback()
	var c NamedCIWatchCandidate
	var pos NamedCIWatchCursor
	var raw []byte
	scan := func(at NamedCIWatchCursor) error {
		return tx.QueryRowContext(ctx, `SELECT expires_at,id,project_id,worker_id,credential_id,identity_json FROM named_ci_watches
 WHERE instance_id=? AND settled_at IS NULL AND expires_at>? AND (expires_at,id)>(?,?) ORDER BY expires_at,id LIMIT 1`,
			s.instanceID, ReceiptTimestamp(time.Now()), at.expiry, at.id).Scan(&pos.expiry, &pos.id, &c.project, &c.worker, &c.credential, &raw)
	}
	err = scan(cursor)
	if errors.Is(err, sql.ErrNoRows) && cursor != (NamedCIWatchCursor{}) {
		err = scan(NamedCIWatchCursor{})
	}
	if errors.Is(err, sql.ErrNoRows) {
		return c, NamedCIWatchCursor{}, nil
	}
	if err != nil {
		return c, cursor, storageError(err)
	}
	c.id, c.expires = pos.id, pos.expiry
	var registered registeredNamedCIWatchIdentity
	if !namedCIWatchID.MatchString(c.id) || len(raw) > 4096 || json.Unmarshal(raw, &registered) != nil || registered.ReaderPin == nil || !registered.ReaderPin.valid() {
		return NamedCIWatchCandidate{}, pos, namedCIWatchNotFound()
	}
	c.ReaderPin = *registered.ReaderPin
	c.Identity = registered.NamedWatchIdentity
	var snapshot staticNamedCIWatchSnapshot
	if err := s.checkNamedCIWatchCandidate(ctx, tx, c, &snapshot); err != nil {
		return NamedCIWatchCandidate{}, pos, err
	}
	return c, pos, nil
}

func (s *Store) checkNamedCIWatchCandidate(ctx context.Context, tx *sql.Tx, c NamedCIWatchCandidate, stored *staticNamedCIWatchSnapshot) error {
	// This lookup never creates a Scope or resolves a bearer: only prior, exact
	// static enrollment is honored and the current connector grant must match.
	revision, err := staticNamedCIConsent(ctx, tx, bearerCredential{id: c.credential, connector: true}, c.project, c.worker)
	if err != nil {
		return err
	}
	if err := s.readNamedCIWatchExact(ctx, tx, c.project, c.worker, c.credential, revision, c.id, c.ReaderPin, stored); err != nil {
		return err
	}
	if stored.ExpiresAt != c.expires || stored.identity != c.Identity {
		return namedCIWatchNotFound()
	}
	return nil
}

func (c NamedCIWatchCandidate) Present() bool { return c.id != "" }

func (s *Store) SettleNamedCIWatchCandidate(ctx context.Context, c NamedCIWatchCandidate, proof reviewprovider.NamedWaitSuccess, publish func(context.Context, *sql.Tx, NamedCIWatchCompletion) error) (NamedCIWatchStatus, error) {
	return s.writeNamedCIWatchCompletion(ctx, c.project, c.worker, c.id, c.ReaderPin, func(identity cimodel.NamedWatchIdentity) bool {
		_, ok := proof.ConsumeExact(identity)
		return ok
	}, publish, func(ctx context.Context, tx *sql.Tx, stored *staticNamedCIWatchSnapshot) error {
		return s.checkNamedCIWatchCandidate(ctx, tx, c, stored)
	})
}
