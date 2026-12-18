package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Retained watches are explicit, finite, private coordination records. A new
// instance can restore them for storage fidelity but cannot read or settle them.
const namedCIWatchSchema = `CREATE TABLE IF NOT EXISTS named_ci_watches(
 id TEXT PRIMARY KEY,
 instance_id TEXT NOT NULL,
 project_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 credential_id TEXT NOT NULL REFERENCES credentials(id) ON DELETE CASCADE,
 identity_json TEXT NOT NULL CHECK(length(CAST(identity_json AS BLOB)) BETWEEN 2 AND 4096),
 expires_at TEXT NOT NULL,
 settled_at TEXT,
 FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id) ON DELETE CASCADE
)`

const NamedCIWatchMaxTTL = 24 * time.Hour

// NamedCIWatchIdentity is an internal, provider-verified snapshot, not wire
// input. AccountID is a provider's nonsecret account identifier; it is not an
// installation token, API credential, consumer secret or machine identity.
type NamedCIWatchIdentity struct {
	Repository, HeadSHA, BaseSHA, MergeSHA, BaseRef, GateRef string
	JobName, CheckName                                       string
	RepositoryID, PullNumber, WorkflowID, RunID, Attempt     int64
	JobID, CheckRunID, CheckSuiteID, CheckAppID, AccountID   int64
}

type NamedCIWatch struct {
	ID        string               `json:"id"`
	Identity  NamedCIWatchIdentity `json:"-"`
	ExpiresAt string               `json:"expires_at"`
	SettledAt *string              `json:"settled_at,omitempty"`
}

var namedCIWatchSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

func (o NamedCIWatchIdentity) valid() bool {
	for _, v := range []int64{o.RepositoryID, o.PullNumber, o.WorkflowID, o.RunID, o.Attempt, o.JobID, o.CheckRunID, o.CheckSuiteID, o.CheckAppID, o.AccountID} {
		if v < 1 {
			return false
		}
	}
	for _, v := range []string{o.HeadSHA, o.BaseSHA, o.MergeSHA} {
		if !namedCIWatchSHA.MatchString(v) || v == strings.Repeat("0", 40) {
			return false
		}
	}
	if o.MergeSHA == o.HeadSHA || o.MergeSHA == o.BaseSHA {
		return false
	}
	for _, v := range []string{o.Repository, o.BaseRef, o.GateRef, o.JobName, o.CheckName} {
		if v == "" || len(v) > 255 || !utf8.ValidString(v) || strings.TrimSpace(v) != v || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

// Revalidate the original actor within the same snapshot as the watch. Normal
// admin impersonation, a different connector credential or a restored DB is
// not authority to consume another worker's retained watch.
func (s *Store) namedCIWatchOwner(ctx context.Context, tx *sql.Tx, scope Scope) (string, error) {
	if scope.ProjectID == "" || scope.WorkerID == "" || scope.sessionProject != "" || scope.readOnly {
		return "", Fail("forbidden", "Named CI watches require a project worker credential.", 403)
	}
	if err := s.authorize(ctx, tx, scope, "write"); err != nil {
		return "", err
	}
	if err := CheckActiveWorker(ctx, tx, scope.ProjectID, scope.WorkerID); err != nil {
		return "", err
	}
	c, err := currentCredential(ctx, tx, scope.tokenHash)
	return c.id, err
}

func namedCIWatchNotFound() error {
	return Fail("not_found", "The named CI watch is unavailable.", 404)
}

func (s *Store) loadNamedCIWatch(ctx context.Context, tx *sql.Tx, scope Scope, id string, now time.Time) (NamedCIWatch, error) {
	credential, err := s.namedCIWatchOwner(ctx, tx, scope)
	if err != nil {
		return NamedCIWatch{}, err
	}
	if len(id) > 128 || !strings.HasPrefix(id, "ci_watch_") {
		return NamedCIWatch{}, namedCIWatchNotFound()
	}
	w := NamedCIWatch{ID: id}
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT identity_json,expires_at,settled_at FROM named_ci_watches
 WHERE id=? AND instance_id=? AND project_id=? AND worker_id=? AND credential_id=? AND expires_at>?`,
		id, s.instanceID, scope.ProjectID, scope.WorkerID, credential, ReceiptTimestamp(now)).
		Scan(&raw, &w.ExpiresAt, &w.SettledAt)
	if errors.Is(err, sql.ErrNoRows) {
		return NamedCIWatch{}, namedCIWatchNotFound()
	}
	if err != nil {
		return NamedCIWatch{}, storageError(err)
	}
	if err = json.Unmarshal([]byte(raw), &w.Identity); err != nil || !w.Identity.valid() {
		return NamedCIWatch{}, Fail("storage_unavailable", "Stored named CI identity is invalid.", 500)
	}
	if err = checkNamedCIRepository(ctx, tx, scope.ProjectID, w.Identity); err != nil {
		return NamedCIWatch{}, err
	}
	return w, nil
}

func checkNamedCIRepository(ctx context.Context, tx *sql.Tx, project string, snapshot NamedCIWatchIdentity) error {
	var name string
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT repository,github_repository_id FROM projects WHERE id=?`, project).Scan(&name, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return namedCIWatchNotFound()
	}
	if err != nil {
		return storageError(err)
	}
	if !strings.EqualFold(name, snapshot.Repository) || id != snapshot.RepositoryID {
		return namedCIWatchNotFound()
	}
	return nil
}

// StartNamedCIWatch stores only immutable IDs selected by trusted provider
// code. It does not run a workflow or call the provider. An exact idempotency
// replay does not extend the expiry or expose a now-ineligible watch.
func (s *Store) StartNamedCIWatch(ctx context.Context, scope Scope, key string, identity NamedCIWatchIdentity, ttl time.Duration) (NamedCIWatch, error) {
	if !identity.valid() || ttl < time.Second || ttl > NamedCIWatchMaxTTL {
		return NamedCIWatch{}, Fail("validation_failed", "A complete named CI identity and bounded lifetime are required.", 400)
	}
	mutation := Mutation{Operation: "named_ci_watch.start", Target: "named_ci_watch", Key: key, Request: struct {
		Identity NamedCIWatchIdentity
		TTL      time.Duration
	}{identity, ttl}}
	raw, err := s.Mutate(ctx, scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
		credential, err := s.namedCIWatchOwner(ctx, tx, scope)
		if err != nil {
			return nil, err
		}
		if err = checkNamedCIRepository(ctx, tx, scope.ProjectID, identity); err != nil {
			return nil, err
		}
		data, err := json.Marshal(identity)
		if err != nil {
			return nil, err
		}
		id := NewID("ci_watch")
		_, err = tx.ExecContext(ctx, `INSERT INTO named_ci_watches(id,instance_id,project_id,worker_id,credential_id,identity_json,expires_at) VALUES(?,?,?,?,?,?,?)`,
			id, s.instanceID, scope.ProjectID, scope.WorkerID, credential, string(data), ReceiptTimestamp(time.Now().Add(ttl)))
		return id, err
	})
	if err != nil {
		return NamedCIWatch{}, err
	}
	var id string
	if err = json.Unmarshal(raw, &id); err != nil {
		return NamedCIWatch{}, Fail("storage_unavailable", "Stored named CI mutation receipt is invalid.", 500)
	}
	return s.ReadNamedCIWatch(ctx, scope, id)
}

func (s *Store) ReadNamedCIWatch(ctx context.Context, scope Scope, id string) (NamedCIWatch, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return NamedCIWatch{}, storageError(err)
	}
	defer tx.Rollback()
	return s.loadNamedCIWatch(ctx, tx, scope, id, time.Now())
}

// SettleNamedCIWatch is only for a trusted caller that independently proved
// success for exactly this identity again. notify appends the one durable inbox
// handoff/event in this transaction; it must never perform external I/O.
func (s *Store) SettleNamedCIWatch(ctx context.Context, scope Scope, key, id string, proven NamedCIWatchIdentity, notify func(context.Context, *sql.Tx, NamedCIWatch) error) (NamedCIWatch, error) {
	if !proven.valid() || notify == nil || len(id) > 128 || !strings.HasPrefix(id, "ci_watch_") {
		return NamedCIWatch{}, Fail("validation_failed", "Exact named CI settlement evidence is required.", 400)
	}
	mutation := Mutation{Operation: "named_ci_watch.settle", Target: id, Key: key, Request: proven}
	_, err := s.Mutate(ctx, scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
		now := time.Now()
		watch, err := s.loadNamedCIWatch(ctx, tx, scope, id, now)
		if err != nil {
			return nil, err
		}
		if watch.Identity != proven {
			return nil, Fail("conflict", "The named CI evidence no longer matches its retained watch.", 409)
		}
		if watch.SettledAt != nil {
			return id, nil
		}
		settled := ReceiptTimestamp(now)
		if _, err = tx.ExecContext(ctx, `UPDATE named_ci_watches SET settled_at=? WHERE id=?`, settled, id); err != nil {
			return nil, err
		}
		watch.SettledAt = &settled
		if err = notify(ctx, tx, watch); err != nil {
			return nil, err
		}
		return id, nil
	})
	if err != nil {
		return NamedCIWatch{}, err
	}
	return s.ReadNamedCIWatch(ctx, scope, id)
}
