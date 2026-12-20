package core

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// NamedCIWatchReaderPin records the server-selected immutable adapter and
// current project configuration revision, never a bearer or caller selection.
type NamedCIWatchReaderPin struct {
	Capability  string
	Fingerprint string
	Revision    int64
	Account     int64
}

func (p NamedCIWatchReaderPin) valid() bool {
	_, err := hex.DecodeString(p.Fingerprint)
	return p.Capability != "" && len(p.Capability) <= 128 && len(p.Fingerprint) == 64 && strings.ToLower(p.Fingerprint) == p.Fingerprint && err == nil && p.Revision > 0 && p.Account > 0
}

type registeredNamedCIWatchIdentity struct {
	NamedCIWatchIdentity
	ReaderPin               *NamedCIWatchReaderPin `json:"reader_pin,omitempty"`
	EnrollmentPauseRevision *int64                 `json:"enrollment_pause_revision,omitempty"`
}

func checkNamedCIWatchConfiguration(ctx context.Context, tx *sql.Tx, project string, pin NamedCIWatchReaderPin) error {
	var revision int64
	var capability string
	var paused bool
	err := tx.QueryRowContext(ctx, `SELECT revision,json_extract(body_json,'$.capability_id'),coalesce(json_extract(body_json,'$.paused'),0)
 FROM review_execution_config WHERE project_id=? ORDER BY revision DESC LIMIT 1`, project).Scan(&revision, &capability, &paused)
	if errors.Is(err, sql.ErrNoRows) {
		return namedCIWatchNotFound()
	}
	if err != nil {
		return storageError(err)
	}
	if paused || revision != pin.Revision || capability != pin.Capability {
		return namedCIWatchNotFound()
	}
	return nil
}

func (s *Store) staticNamedCIRegistrationOwner(ctx context.Context, tx *sql.Tx, scope Scope) (string, int64, error) {
	credential, err := s.namedCIWatchOwner(ctx, tx, scope)
	if err != nil {
		return "", 0, err
	}
	var eligible bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credentials c
 WHERE c.id=? AND c.is_admin=0 AND c.revoked=0
   AND EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=c.id AND b.project_id=? AND b.worker_id IN (?, '*'))
   AND NOT EXISTS(SELECT 1 FROM oauth_grants g WHERE g.credential_id=c.id))`, credential, scope.ProjectID, scope.WorkerID).Scan(&eligible)
	if err != nil {
		return "", 0, storageError(err)
	}
	if !eligible {
		return "", 0, Fail("forbidden", "Durable CI watches require the current static worker connector.", 403)
	}
	var revision int64
	var paused bool
	err = tx.QueryRowContext(ctx, `SELECT revision,paused FROM worker_pause_state WHERE project_id=? AND worker_id=?`, scope.ProjectID, scope.WorkerID).Scan(&revision, &paused)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", 0, storageError(err)
	}
	if paused {
		return "", 0, Fail("forbidden", "Durable CI watches require an unpaused worker.", 403)
	}
	return credential, revision, nil
}

// NamedCIWatchEnrollment seals pre-provider local eligibility; it is not
// wire input or authority by itself. The writer rechecks it before insertion.
type NamedCIWatchEnrollment struct {
	credential, project, worker string
	pauseRevision               int64
	pin                         NamedCIWatchReaderPin
	Repository                  string
	RepositoryID                int64
}

func (s *Store) PreflightNamedCIWatchEnrollment(ctx context.Context, scope Scope, pin NamedCIWatchReaderPin) (NamedCIWatchEnrollment, error) {
	var request NamedCIWatchEnrollment
	if !pin.valid() {
		return request, namedCIWatchNotFound()
	}
	err := s.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		request.credential, request.pauseRevision, err = s.staticNamedCIRegistrationOwner(ctx, tx, scope)
		if err != nil {
			return err
		}
		request.project, request.worker, request.pin = scope.ProjectID, scope.WorkerID, pin
		if err = checkNamedCIWatchConfiguration(ctx, tx, scope.ProjectID, pin); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT repository,github_repository_id FROM projects WHERE id=?`, scope.ProjectID).Scan(&request.Repository, &request.RepositoryID)
	})
	if err != nil {
		return NamedCIWatchEnrollment{}, err
	}
	return request, nil
}

// NamedCIWatchIntent is the immutable request fingerprint independent of the
// provider observation. A retry after completion can recover the same receipt.
type NamedCIWatchIntent struct {
	PullNumber, WorkflowID    int64
	HeadSHA, BaseSHA, JobName string
	TTL                       time.Duration
}

const (
	NamedCIWatchSweepInterval    = 30 * time.Second
	NamedCIWatchPermitWaitBudget = reviewprovider.CIObservationTimeout + 5*time.Second
	// A reserved sweep can wait behind one already-admitted enrollment.
	namedCIWatchSweepSlot = NamedCIWatchSweepInterval + NamedCIWatchPermitWaitBudget + reviewprovider.CIObservationTimeout + 5*time.Second
)

func namedCIEnrollmentMutation(key string, owner NamedCIWatchEnrollment, intent NamedCIWatchIntent) Mutation {
	return Mutation{Operation: "named_ci_watch.enroll", Target: "named_ci_watch", Key: key,
		Request: struct {
			Pin    NamedCIWatchReaderPin
			Intent NamedCIWatchIntent
		}{owner.pin, intent}}
}
func (s *Store) readNamedCIEnrollmentReceipt(ctx context.Context, scope Scope, raw json.RawMessage, owner NamedCIWatchEnrollment) (NamedCIWatch, error) {
	var id string
	if err := json.Unmarshal(raw, &id); err != nil {
		return NamedCIWatch{}, storageError(err)
	}
	var watch NamedCIWatch
	err := s.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		credential, revision, err := s.staticNamedCIRegistrationOwner(ctx, tx, scope)
		if err != nil {
			return err
		}
		if credential != owner.credential || revision != owner.pauseRevision {
			return namedCIWatchNotFound()
		}
		var settled sql.NullString
		snap, err := s.loadStaticNamedCIWatchReceipt(ctx, tx, id, time.Now(), &settled)
		if err != nil {
			return err
		}
		if snap.project != scope.ProjectID || snap.worker != scope.WorkerID || snap.credential != credential || snap.readerPin != owner.pin {
			return namedCIWatchNotFound()
		}
		watch = NamedCIWatch{ID: id, ExpiresAt: snap.expiresAt}
		if settled.Valid {
			watch.SettledAt = &settled.String
		}
		return nil
	})
	return watch, err
}
func (s *Store) ReplayNamedCIWatchEnrollment(ctx context.Context, scope Scope, key string, owner NamedCIWatchEnrollment, intent NamedCIWatchIntent) (NamedCIWatch, bool, error) {
	raw, ok, err := s.Replay(ctx, scope, namedCIEnrollmentMutation(key, owner, intent))
	if err != nil || !ok {
		return NamedCIWatch{}, ok, err
	}
	watch, err := s.readNamedCIEnrollmentReceipt(ctx, scope, raw, owner)
	return watch, true, err
}

// EnrollNamedCIWatch commits one finite, exact consent from the existing
// authenticated static connector. A fresh opaque provider witness is needed
// for a new entry, not for an exact idempotency replay.
func (s *Store) EnrollNamedCIWatch(ctx context.Context, scope Scope, key string, expected NamedCIWatchEnrollment,
	identity NamedCIWatchIdentity, proof reviewprovider.NamedWaitRegistration, intent NamedCIWatchIntent) (NamedCIWatch, error) {
	if !identity.Valid() || !expected.pin.valid() || identity.AccountID != expected.pin.Account || identity.RepositoryID != expected.RepositoryID || !strings.EqualFold(identity.Repository, expected.Repository) || intent.TTL < time.Second || intent.TTL > NamedCIWatchMaxTTL ||
		identity.PullNumber != intent.PullNumber || identity.WorkflowID != intent.WorkflowID || identity.HeadSHA != intent.HeadSHA || identity.BaseSHA != intent.BaseSHA || identity.JobName != intent.JobName ||
		key == "" || expected.project != scope.ProjectID || expected.worker != scope.WorkerID {
		return NamedCIWatch{}, namedCIWatchNotFound()
	}
	data, err := json.Marshal(registeredNamedCIWatchIdentity{identity, &expected.pin, &expected.pauseRevision})
	if err != nil {
		return NamedCIWatch{}, err
	}
	var inserted NamedCIWatch
	raw, err := s.Mutate(ctx, scope, namedCIEnrollmentMutation(key, expected, intent), func(ctx context.Context, tx *sql.Tx) (any, error) {
		credential, revision, err := s.staticNamedCIRegistrationOwner(ctx, tx, scope)
		if err != nil {
			return nil, err
		}
		if credential != expected.credential || revision != expected.pauseRevision {
			return nil, namedCIWatchNotFound()
		}
		if err = checkNamedCIWatchConfiguration(ctx, tx, scope.ProjectID, expected.pin); err != nil {
			return nil, err
		}
		if err = checkNamedCIRepository(ctx, tx, scope.ProjectID, identity); err != nil {
			return nil, err
		}
		if !proof.ConsumeExact(identity) {
			return nil, Fail("conflict", "Fresh exact running CI proof is required.", 409)
		}
		now := time.Now()
		deadline := now.Add(intent.TTL)
		stamp := ReceiptTimestamp(now)
		var existing, owner, expires string
		err = tx.QueryRowContext(ctx, `SELECT id,credential_id,expires_at FROM named_ci_watches
   WHERE instance_id=? AND project_id=? AND worker_id=? AND expires_at>? AND identity_json=? ORDER BY id LIMIT 1`,
			s.instanceID, scope.ProjectID, scope.WorkerID, stamp, string(data)).Scan(&existing, &owner, &expires)
		if err == nil {
			if owner != credential {
				return nil, Fail("conflict", "An equivalent named CI watch is already enrolled.", 409)
			}
			// A new key may reuse an equivalent watch only if it lasts as long as asked.
			expiry, parseErr := time.Parse(time.RFC3339Nano, expires)
			if parseErr != nil || ReceiptTimestamp(expiry) != expires || expiry.Before(deadline) {
				return nil, Fail("conflict", "The equivalent named CI watch does not cover the requested lifetime.", 409)
			}
			return existing, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var total, own int
		var earliest sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(CASE WHEN project_id=? AND worker_id=? THEN 1 END),MIN(expires_at)
   FROM named_ci_watches WHERE instance_id=? AND expires_at>? AND settled_at IS NULL`, scope.ProjectID, scope.WorkerID, s.instanceID, stamp).Scan(&total, &own, &earliest)
		if err != nil {
			return nil, err
		}
		if err := checkNamedCIWatchSweepAdmission(now, deadline, total, earliest); err != nil {
			return nil, err
		}
		if own >= 4 && expected.pauseRevision > 0 {
			stale, err := s.countPastPauseNamedCIWatches(ctx, tx, scope, expected.pauseRevision, stamp)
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
		_, err = tx.ExecContext(ctx, `INSERT INTO named_ci_watches(id,instance_id,project_id,worker_id,credential_id,identity_json,expires_at) VALUES(?,?,?,?,?,?,?)`,
			id, s.instanceID, scope.ProjectID, scope.WorkerID, credential, string(data), expiresAt)
		if err != nil {
			return nil, err
		}
		inserted = NamedCIWatch{ID: id, ExpiresAt: expiresAt}
		return id, nil
	})
	if err != nil {
		return NamedCIWatch{}, err
	}
	// A fresh insert and its receipt were committed together. Only this call
	// may return that snapshot; existing rows and replays still recheck scope.
	if inserted.ID != "" {
		return inserted, nil
	}
	return s.readNamedCIEnrollmentReceipt(ctx, scope, raw, expected)
}

// NamedCIWatchCandidate exposes facts for one in-process observation and
// carries the opaque retained snapshot used for final static revalidation.
type NamedCIWatchCandidate struct {
	Identity  NamedCIWatchIdentity
	ReaderPin NamedCIWatchReaderPin
	retained  staticNamedCIWatch
}

func (s *Store) ReadNamedCIWatchCandidate(ctx context.Context, id string) (NamedCIWatchCandidate, error) {
	snap, err := s.readStaticNamedCIWatch(ctx, id)
	if err != nil {
		return NamedCIWatchCandidate{}, err
	}
	if !snap.readerPin.valid() {
		return NamedCIWatchCandidate{}, namedCIWatchNotFound()
	}
	return NamedCIWatchCandidate{snap.identity, snap.readerPin, snap}, nil
}
func (s *Store) SettleNamedCIWatchCandidate(ctx context.Context, c NamedCIWatchCandidate, proof reviewprovider.NamedWaitSuccess) (NamedCIWatch, error) {
	if !c.retained.readerPin.valid() || c.retained.identity != c.Identity || c.retained.readerPin != c.ReaderPin {
		return NamedCIWatch{}, namedCIWatchNotFound()
	}
	return s.settleSealedStaticNamedCIWatch(ctx, c.retained, proof)
}

// Only a positively identified earlier pause epoch frees one of the current
// owner's slots, never the instance limit. Old rows and receipts are kept.
func (s *Store) countPastPauseNamedCIWatches(ctx context.Context, tx *sql.Tx, scope Scope, revision int64, stamp string) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT identity_json FROM named_ci_watches
 WHERE instance_id=? AND project_id=? AND worker_id=? AND settled_at IS NULL AND expires_at>?`, s.instanceID, scope.ProjectID, scope.WorkerID, stamp)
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
		if namedCIWatchPastPauseEpoch(raw, revision) {
			count++
		}
	}
	return count, rows.Err()
}

func namedCIWatchPastPauseEpoch(raw string, revision int64) bool {
	var stored registeredNamedCIWatchIdentity
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &stored) != nil ||
		!stored.NamedCIWatchIdentity.Valid() || stored.ReaderPin == nil || !stored.ReaderPin.valid() ||
		stored.AccountID != stored.ReaderPin.Account || stored.EnrollmentPauseRevision == nil ||
		*stored.EnrollmentPauseRevision < 0 || *stored.EnrollmentPauseRevision >= revision {
		return false
	}
	// Noncanonical, malformed or ambiguous retained rows keep their slot.
	canonical, err := json.Marshal(stored)
	return err == nil && string(canonical) == raw
}

func checkNamedCIWatchSweepAdmission(now, deadline time.Time, unsettled int, earliest sql.NullString) error {
	if unsettled >= 64 {
		return Fail("overloaded", "The durable named CI watch limit is reached.", 429)
	}
	if !namedCIWatchHasSweepCapacity(now, deadline, unsettled, earliest) {
		return Fail("overloaded", "There is not enough scheduling capacity to reserve this named CI watch.", 429)
	}
	return nil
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
