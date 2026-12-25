package core

import (
	"context"
	"database/sql"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
)

// NamedCIWatchCompletion describes the message to publish in the same
// transaction as the receipt. Provider input cannot choose its destination.
type NamedCIWatchCompletion struct {
	WatchID, ProjectID, WorkerID, SettledAt string
	Identity                                cimodel.NamedWatchIdentity
}

func (s *Store) commitNamedCIWatchCompletion(ctx context.Context, scope Scope, id string, pin NamedCIWatchReaderPin, consume func(cimodel.NamedWatchIdentity) bool, publish func(context.Context, *sql.Tx, NamedCIWatchCompletion) error) (NamedCIWatchStatus, error) {
	return s.writeNamedCIWatchCompletion(ctx, scope.ProjectID, scope.WorkerID, id, pin, consume, publish, func(ctx context.Context, tx *sql.Tx, stored *staticNamedCIWatchSnapshot) error {
		return s.readNamedCIWatchStatusTx(ctx, tx, scope, id, pin, stored)
	})
}

func (s *Store) writeNamedCIWatchCompletion(ctx context.Context, project, worker, id string, pin NamedCIWatchReaderPin, consume func(cimodel.NamedWatchIdentity) bool, publish func(context.Context, *sql.Tx, NamedCIWatchCompletion) error, recheck func(context.Context, *sql.Tx, *staticNamedCIWatchSnapshot) error) (NamedCIWatchStatus, error) {
	var result NamedCIWatchStatus
	if !pin.valid() || !namedCIWatchID.MatchString(id) || consume == nil || publish == nil {
		return result, namedCIWatchNotFound()
	}
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var stored staticNamedCIWatchSnapshot
		if err := recheck(ctx, tx, &stored); err != nil {
			return err
		}
		// A receipt replay has the same proof requirements as first settlement.
		if !consume(stored.identity) {
			return Fail("conflict", "Fresh exact named CI settlement evidence is required.", 409)
		}
		result = stored.NamedCIWatchStatus
		if stored.SettledAt != nil {
			return nil
		}
		stamp := ReceiptTimestamp(time.Now())
		updated, err := tx.ExecContext(ctx, `UPDATE named_ci_watches SET settled_at=?
 WHERE id=? AND instance_id=? AND project_id=? AND worker_id=? AND credential_id=? AND expires_at=? AND expires_at>? AND settled_at IS NULL`,
			stamp, id, s.instanceID, project, worker, stored.credential, stored.ExpiresAt, stamp)
		if err != nil {
			return err
		}
		count, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return namedCIWatchNotFound()
		}
		result.SettledAt = &stamp
		return publish(ctx, tx, NamedCIWatchCompletion{id, project, worker, stamp, stored.identity})
	})
	if err != nil {
		return NamedCIWatchStatus{}, err
	}
	return result, nil
}
