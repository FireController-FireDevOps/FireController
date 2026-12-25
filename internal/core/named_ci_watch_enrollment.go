package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// NamedCIWatchIntent identifies an explicitly requested finite watch. Run,
// numbered attempt and job identity come only from the sealed provider witness.
type NamedCIWatchIntent struct {
	PullNumber, WorkflowID    int64
	HeadSHA, BaseSHA, JobName string
	TTL                       time.Duration
}

const (
	NamedCIWatchMaxTTL           = 24 * time.Hour
	NamedCIWatchSweepInterval    = 30 * time.Second
	NamedCIWatchPermitWaitBudget = reviewprovider.CIObservationTimeout + 5*time.Second
	// A reserved sweep can wait behind one already-admitted enrollment.
	namedCIWatchSweepSlot = NamedCIWatchSweepInterval + NamedCIWatchPermitWaitBudget + reviewprovider.CIObservationTimeout + 5*time.Second
)

func (i NamedCIWatchIntent) valid() bool {
	return i.PullNumber > 0 && i.PullNumber <= 2147483647 &&
		lowerNamedCIHex(i.HeadSHA, 40) && lowerNamedCIHex(i.BaseSHA, 40) &&
		i.TTL >= 5*time.Minute && i.TTL <= NamedCIWatchMaxTTL && i.TTL%time.Second == 0 &&
		(reviewprovider.CIMainJobSelector{WorkflowID: i.WorkflowID, Name: i.JobName}).Valid()
}

func lowerNamedCIHex(value string, width int) bool {
	if len(value) != width {
		return false
	}
	var nonzero bool
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
		nonzero = nonzero || c != '0'
	}
	return nonzero
}

func namedCIEnrollmentMutation(key string, owner NamedCIWatchEnrollment, intent NamedCIWatchIntent, recheck func(context.Context, *sql.Tx) error) Mutation {
	return Mutation{
		Operation: "named_ci_watch.enroll", Target: "named_ci_watch", Key: key, Authorize: recheck,
		Request: struct {
			Pin                         NamedCIWatchReaderPin
			Intent                      NamedCIWatchIntent
			Project, Worker, Credential string
			PauseRevision               int64
		}{owner.pin, intent, owner.project, owner.worker, owner.credential, owner.pauseRevision},
	}
}

func (s *Store) authorizeNamedCIEnrollment(ctx context.Context, tx *sql.Tx, scope Scope, owner NamedCIWatchEnrollment) error {
	credential, revision, err := s.staticNamedCIRegistrationOwner(ctx, tx, scope)
	if err != nil {
		return err
	}
	if !owner.pin.valid() || owner.project != scope.ProjectID || owner.worker != scope.WorkerID || owner.credential != credential || owner.pauseRevision != revision {
		return namedCIWatchNotFound()
	}
	if err := checkNamedCIWatchConfiguration(ctx, tx, scope.ProjectID, owner.pin); err != nil {
		return err
	}
	var repo string
	var repositoryID int64
	if err := tx.QueryRowContext(ctx, `SELECT repository,github_repository_id FROM projects WHERE id=?`, scope.ProjectID).Scan(&repo, &repositoryID); err != nil {
		return storageError(err)
	}
	if repositoryID != owner.RepositoryID || !strings.EqualFold(repo, owner.Repository) {
		return namedCIWatchNotFound()
	}
	return nil
}

func (s *Store) namedCIWatchReplayOutput(ctx context.Context, scope Scope, raw json.RawMessage, pin NamedCIWatchReaderPin) (NamedCIWatchStatus, error) {
	var id string
	if json.Unmarshal(raw, &id) != nil || !namedCIWatchID.MatchString(id) {
		return NamedCIWatchStatus{}, Fail("storage_unavailable", "Stored named CI enrollment receipt is invalid.", 500)
	}
	return s.ReadNamedCIWatchStatus(ctx, scope, id, pin)
}

// ReplayNamedCIWatchEnrollment avoids a fresh provider read for the same
// admitted request only. It does not resurrect expired/revoked consent.
func (s *Store) ReplayNamedCIWatchEnrollment(ctx context.Context, scope Scope, key string, owner NamedCIWatchEnrollment, intent NamedCIWatchIntent) (NamedCIWatchStatus, bool, error) {
	if !intent.valid() {
		return NamedCIWatchStatus{}, false, namedCIWatchNotFound()
	}
	recheck := func(ctx context.Context, tx *sql.Tx) error {
		return s.authorizeNamedCIEnrollment(ctx, tx, scope, owner)
	}
	raw, ok, err := s.Replay(ctx, scope, namedCIEnrollmentMutation(key, owner, intent, recheck))
	if err != nil || !ok {
		return NamedCIWatchStatus{}, ok, err
	}
	result, err := s.namedCIWatchReplayOutput(ctx, scope, raw, owner.pin)
	return result, true, err
}

// EnrollNamedCIWatch records finite local consent after exact provider proof.
// This does not register an endpoint, schedule a sweep, or contact a provider.
func (s *Store) EnrollNamedCIWatch(ctx context.Context, scope Scope, key string, owner NamedCIWatchEnrollment, identity cimodel.NamedWatchIdentity, proof reviewprovider.NamedWaitRegistration, intent NamedCIWatchIntent) (NamedCIWatchStatus, error) {
	return s.enrollNamedCIWatch(ctx, scope, key, owner, identity, proof.ConsumeExact, intent)
}

func (s *Store) enrollNamedCIWatch(ctx context.Context, scope Scope, key string, owner NamedCIWatchEnrollment, identity cimodel.NamedWatchIdentity, consume func(cimodel.NamedWatchIdentity) bool, intent NamedCIWatchIntent) (NamedCIWatchStatus, error) {
	if !intent.valid() || !identity.Valid() || identity.AccountID != owner.pin.Account || identity.RepositoryID != owner.RepositoryID ||
		!strings.EqualFold(identity.Repository, owner.Repository) || identity.PullNumber != intent.PullNumber || identity.WorkflowID != intent.WorkflowID ||
		identity.HeadSHA != intent.HeadSHA || identity.BaseSHA != intent.BaseSHA || identity.JobName != intent.JobName || consume == nil {
		return NamedCIWatchStatus{}, namedCIWatchNotFound()
	}
	data, err := json.Marshal(registeredNamedCIWatchIdentity{identity, &owner.pin, &owner.pauseRevision})
	if err != nil || len(data) > 4096 {
		return NamedCIWatchStatus{}, namedCIWatchNotFound()
	}
	recheck := func(ctx context.Context, tx *sql.Tx) error {
		return s.authorizeNamedCIEnrollment(ctx, tx, scope, owner)
	}
	var inserted NamedCIWatchStatus
	raw, err := s.Mutate(ctx, scope, namedCIEnrollmentMutation(key, owner, intent, recheck), func(ctx context.Context, tx *sql.Tx) (any, error) {
		if !consume(identity) {
			return nil, Fail("conflict", "Fresh exact running CI proof is required.", 409)
		}
		now := time.Now()
		deadline := now.Add(intent.TTL)
		stamp := ReceiptTimestamp(now)
		// At most 256 live rows can be admitted on each instance. Prune the
		// oldest expired rows in bounded batches without touching foreign
		// instances or live consent. Receipt keys retain their own lifetime.
		if _, err := tx.ExecContext(ctx, `DELETE FROM named_ci_watches WHERE id IN (
 SELECT id FROM named_ci_watches WHERE instance_id=? AND expires_at<=? ORDER BY expires_at,id LIMIT 64)`,
			s.instanceID, stamp); err != nil {
			return nil, err
		}
		var existing, credential, expires string
		err := tx.QueryRowContext(ctx, `SELECT id,credential_id,expires_at FROM named_ci_watches
WHERE instance_id=? AND project_id=? AND worker_id=? AND expires_at>? AND identity_json=? ORDER BY id LIMIT 1`,
			s.instanceID, scope.ProjectID, scope.WorkerID, stamp, string(data)).Scan(&existing, &credential, &expires)
		switch {
		case err == nil && credential == owner.credential:
			expiry, parseErr := time.Parse(time.RFC3339Nano, expires)
			if parseErr != nil || ReceiptTimestamp(expiry) != expires || expiry.Before(deadline) {
				return nil, Fail("conflict", "The equivalent named CI watch does not cover the requested lifetime.", 409)
			}
			return existing, nil
		case err == nil:
			return nil, Fail("conflict", "An equivalent named CI watch is already enrolled.", 409)
		case !errors.Is(err, sql.ErrNoRows):
			return nil, err
		}
		var total, own, live int
		var earliest sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT COUNT(CASE WHEN settled_at IS NULL THEN 1 END),
 COUNT(CASE WHEN project_id=? AND worker_id=? AND settled_at IS NULL THEN 1 END), COUNT(*), MIN(CASE WHEN settled_at IS NULL THEN expires_at END)
 FROM named_ci_watches WHERE instance_id=? AND expires_at>?`, scope.ProjectID, scope.WorkerID, s.instanceID, stamp).Scan(&total, &own, &live, &earliest)
		if err != nil {
			return nil, err
		}
		if total >= 64 || live >= 256 || !namedCIWatchHasSweepCapacity(now, deadline, total, earliest) {
			return nil, Fail("overloaded", "The durable named CI watch limit is reached.", 429)
		}
		if own >= 4 && owner.pauseRevision > 0 {
			stale, err := s.countPastPauseNamedCIWatches(ctx, tx, owner, stamp)
			if err != nil {
				return nil, err
			}
			own -= stale
		}
		if own >= 4 {
			return nil, Fail("overloaded", "The durable named CI watch limit is reached.", 429)
		}
		id := NewID("ci_watch")
		expiresAt := ReceiptTimestamp(deadline)
		_, err = tx.ExecContext(ctx, `INSERT INTO named_ci_watches(id,instance_id,project_id,worker_id,credential_id,identity_json,expires_at)
 VALUES(?,?,?,?,?,?,?)`, id, s.instanceID, scope.ProjectID, scope.WorkerID, owner.credential, string(data), expiresAt)
		if err != nil {
			return nil, err
		}
		inserted = NamedCIWatchStatus{ID: id, ExpiresAt: expiresAt}
		return id, nil
	})
	if err != nil {
		return NamedCIWatchStatus{}, err
	}
	// A fresh insert and its receipt were committed together. Only this call
	// may return that snapshot; existing rows and replays still recheck scope.
	if inserted.ID != "" {
		return inserted, nil
	}
	return s.namedCIWatchReplayOutput(ctx, scope, raw, owner.pin)
}

// Only a positively identified prior pause epoch releases the current owner's
// pending slot, never the instance limits. Retain old rows and their receipts.
// This runs after the bounded live-row count under enrollment's writer.
func (s *Store) countPastPauseNamedCIWatches(ctx context.Context, tx *sql.Tx, owner NamedCIWatchEnrollment, stamp string) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT identity_json FROM named_ci_watches
 WHERE instance_id=? AND project_id=? AND worker_id=? AND settled_at IS NULL AND expires_at>?`, s.instanceID, owner.project, owner.worker, stamp)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return 0, err
		}
		if namedCIWatchPastPauseEpoch(raw, owner.pauseRevision) {
			count++
		}
	}
	return count, rows.Err()
}

func namedCIWatchPastPauseEpoch(raw string, revision int64) bool {
	var stored registeredNamedCIWatchIdentity
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &stored) != nil ||
		!stored.NamedWatchIdentity.Valid() || stored.ReaderPin == nil || !stored.ReaderPin.valid() ||
		stored.AccountID != stored.ReaderPin.Account || stored.EnrollmentPauseRevision == nil ||
		*stored.EnrollmentPauseRevision < 0 || *stored.EnrollmentPauseRevision >= revision {
		return false
	}
	// Noncanonical, malformed or ambiguous retained rows keep their slot.
	canonical, err := json.Marshal(stored)
	return err == nil && string(canonical) == raw
}

// Budget a complete pass without taking capacity already reserved by an earlier watch.
func namedCIWatchHasSweepCapacity(now, deadline time.Time, unsettled int, earliest sql.NullString) bool {
	horizon := now.Add(time.Duration(unsettled+1) * namedCIWatchSweepSlot)
	if !deadline.After(horizon) || earliest.Valid != (unsettled > 0) {
		return false
	}
	if !earliest.Valid {
		return true
	}
	expiry, err := time.Parse(time.RFC3339Nano, earliest.String)
	return err == nil && ReceiptTimestamp(expiry) == earliest.String && expiry.After(horizon)
}
