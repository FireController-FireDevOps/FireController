package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"
)

// staticNamedCIWatch is a snapshot, not bearer authority. A future supervisor
// must revalidate it in its final settlement transaction. This layer neither
// contacts a provider nor publishes an inbox message.
type staticNamedCIWatch struct {
	id, instance, project, worker, credential, principal, expiresAt string
	identity                                                        NamedCIWatchIdentity
	pauseRevision                                                   int64
	readerPin                                                       NamedCIWatchReaderPin
}

func (s *Store) readStaticNamedCIWatch(ctx context.Context, id string) (staticNamedCIWatch, error) {
	var watch staticNamedCIWatch
	err := s.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		watch, err = s.loadStaticNamedCIWatch(ctx, tx, id, time.Now())
		return err
	})
	if err != nil {
		return staticNamedCIWatch{}, err
	}
	return watch, nil
}

// revalidateStaticNamedCIWatch is the second local authority check, to be
// called inside the same writer transaction as any eventual settlement. It
// does not authenticate provider proof or authorize a write by itself.
func (s *Store) revalidateStaticNamedCIWatch(ctx context.Context, tx *sql.Tx, expected staticNamedCIWatch, now time.Time, receipt *sql.NullString) error {
	current, err := s.loadStaticNamedCIWatchReceipt(ctx, tx, expected.id, now, receipt)
	if err != nil {
		return err
	}
	if current != expected {
		return namedCIWatchNotFound()
	}
	return nil
}

func (s *Store) loadStaticNamedCIWatch(ctx context.Context, tx *sql.Tx, id string, now time.Time) (staticNamedCIWatch, error) {
	return s.loadStaticNamedCIWatchReceipt(ctx, tx, id, now, nil)
}

// A nonnil receipt pointer permits a read of an already-settled row, but
// does not bypass revalidation of the original authority.
func (s *Store) loadStaticNamedCIWatchReceipt(ctx context.Context, tx *sql.Tx, id string, now time.Time, receipt *sql.NullString) (staticNamedCIWatch, error) {
	var unavailable staticNamedCIWatch
	var settled sql.NullString
	if len(id) != len("ci_watch_")+32 || !namedCIWatchID.MatchString(id) {
		return unavailable, namedCIWatchNotFound()
	}
	watch := staticNamedCIWatch{id: id, instance: s.instanceID}
	var identity string
	var credential bearerCredential
	// OAuth grants have a unique FK to the original credential and are
	// retained even after revocation. Reject their presence, not just active
	// grants/access tokens: a revoked bearer must not become static consent.
	// No credential hash is selected or reconstructed.
	err := tx.QueryRowContext(ctx, `SELECT w.project_id,w.worker_id,w.credential_id,c.principal_id,w.identity_json,w.expires_at,w.settled_at,
 EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=c.id)
 FROM named_ci_watches w JOIN credentials c ON c.id=w.credential_id
 WHERE w.id=? AND w.instance_id=? AND w.expires_at>?
   AND c.revoked=0 AND c.is_admin=0
   AND NOT EXISTS(SELECT 1 FROM oauth_grants o WHERE o.credential_id=c.id)`,
		id, s.instanceID, ReceiptTimestamp(now)).Scan(
		&watch.project, &watch.worker, &watch.credential, &watch.principal, &identity, &watch.expiresAt, &settled, &credential.connector)
	if errors.Is(err, sql.ErrNoRows) {
		return unavailable, namedCIWatchNotFound()
	}
	if err != nil {
		return unavailable, storageError(err)
	}
	if receipt == nil && settled.Valid {
		return unavailable, namedCIWatchNotFound()
	}
	if stamp, err := time.Parse(time.RFC3339Nano, watch.expiresAt); err != nil ||
		ReceiptTimestamp(stamp) != watch.expiresAt || !stamp.After(now) {
		return unavailable, namedCIWatchNotFound()
	}
	if watch.project == "" || watch.worker == "" || watch.credential == "" || watch.principal == "" {
		return unavailable, namedCIWatchNotFound()
	}
	if err := checkProjectNotArchived(ctx, tx, watch.project); err != nil {
		return unavailable, err
	}

	// Use exactly the active-worker/read/write membership evaluated for a
	// normal connector tool, without authenticating a synthetic request.
	credential.id, credential.principal = watch.credential, watch.principal
	binding, err := currentConnectorAccess(ctx, tx, credential, watch.project, watch.worker)
	if err != nil {
		var denied *Error
		if errors.As(err, &denied) && denied.Status == http.StatusUnauthorized {
			return unavailable, namedCIWatchNotFound()
		}
		return unavailable, err
	}
	if !binding.write || !slices.Contains(binding.Workers, watch.worker) {
		return unavailable, namedCIWatchNotFound()
	}
	var paused int
	err = tx.QueryRowContext(ctx, `SELECT revision,paused FROM worker_pause_state WHERE project_id=? AND worker_id=?`,
		watch.project, watch.worker).Scan(&watch.pauseRevision, &paused)
	switch {
	case errors.Is(err, sql.ErrNoRows): // No pause has ever been set.
	case err != nil:
		return unavailable, storageError(err)
	case paused != 0 || watch.pauseRevision < 1:
		return unavailable, namedCIWatchNotFound()
	}

	var registered registeredNamedCIWatchIdentity
	if err = json.Unmarshal([]byte(identity), &registered); err != nil || !registered.NamedCIWatchIdentity.Valid() {
		return unavailable, Fail("storage_unavailable", "Stored named CI identity is invalid.", 500)
	}
	watch.identity = registered.NamedCIWatchIdentity
	if registered.ReaderPin != nil {
		watch.readerPin = *registered.ReaderPin
		if !watch.readerPin.valid() || watch.readerPin.Account != watch.identity.AccountID ||
			registered.EnrollmentPauseRevision == nil || *registered.EnrollmentPauseRevision != watch.pauseRevision {
			return unavailable, namedCIWatchNotFound()
		}
		if err = checkNamedCIWatchConfiguration(ctx, tx, watch.project, watch.readerPin); err != nil {
			return unavailable, err
		}
	}
	if err = checkNamedCIRepository(ctx, tx, watch.project, watch.identity); err != nil {
		return unavailable, err
	}
	if receipt != nil {
		*receipt = settled
	}
	return watch, nil
}
