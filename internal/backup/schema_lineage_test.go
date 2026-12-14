package backup

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/reviews"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestCurrentReviewSchemaRestorableBackup(t *testing.T) {
	fixture := historyInventoryAPIFixture(t)
	store, dir := fixture.store, fixture.dir
	var revision int64
	fixture.request(t, http.MethodPost, "/api/v1/projects/"+fixture.project+"/reviews/observations",
		reviews.ObservationRequest{
			ExpectedRevision: &revision,
			RepositoryID:     991,
			Source:           "schema-lineage",
			ObservedAt:       time.Now().UTC().Format(time.RFC3339Nano),
			Queue: []reviews.PullInput{{
				Number: 7, Title: "Retained merged PR", State: "merged", BaseRef: "main",
				HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40),
				CIState: "success", Mergeability: "mergeable", Complete: true,
			}},
		})
	const logical = "SELECT project_id, number, version_revision, title, state, head_sha, base_ref, base_sha FROM review_pull_versions ORDER BY project_id,number,version_revision"
	beforeStartup := restoreRows(t, store.DB(), logical)
	if len(beforeStartup) == 0 {
		t.Fatal("fixture did not retain pull facts before startup")
	}
	if err := reviews.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if afterStartup := restoreRows(t, store.DB(), logical); !reflect.DeepEqual(beforeStartup, afterStartup) {
		t.Fatalf("startup changed retained pull facts: before %v, after %v", beforeStartup, afterStartup)
	}
	versions, err := validateSchema(t.Context(), store.DB(), false)
	if err != nil || versions["reviews"] != reviews.ReviewRetirementOwnershipSchemaVersion {
		t.Fatal("current schema failed independent inventory", versions, err)
	}
	// A genuine current catalog is not the retained derived v17 view
	// contracts, even though all five older names remain present.
	if err := validateHistoryViewsForVersion(t.Context(), store.DB(), reviews.ReviewTopologySchemaVersion); err == nil {
		t.Fatal("current queue-order view was accepted as v17")
	}
	original := backupRows(t, store.DB())
	bundle, err := Create(t.Context(), store, dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	immutable := restoreTree(t, bundle.Path)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "inactive")
	restored, err := Restore(t.Context(), bundle.Path, destination)
	if err != nil || restored.State != "inactive" {
		t.Fatal(restored, err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	retained := backupRows(t, db)
	for _, table := range []string{"review_snapshots", "review_workspace", "review_pull_versions", "review_pull_memberships", "review_current_pulls", "review_hosted_discovery_state", "review_queue_versions", "review_queue_snapshots"} {
		if retained[table] != original[table] {
			t.Fatal("restoration changed", table)
		}
	}
	if !reflect.DeepEqual(immutable, restoreTree(t, bundle.Path)) {
		t.Fatal("inspection/restore changed bundle")
	}
}

type failInstalledStampRead struct {
	sqlReader
	cause error
}

func (r failInstalledStampRead) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "substr(key,8)") {
		return nil, r.cause
	}
	return r.sqlReader.QueryContext(ctx, query, args...)
}

type interruptInstalledRecoveryRead struct {
	sqlReader
	deadline context.Context
	query    string
}

func (r interruptInstalledRecoveryRead) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, r.query) {
		ctx = r.deadline
	}
	return r.sqlReader.QueryRowContext(ctx, query, args...)
}

func TestInstalledRecoveryReadDeadlineDistinguishedFromInvalidData(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	if status, err := readRecoveryStatus(ctx, f.store.DB()); err != nil || status.State != "ordinary" {
		t.Fatalf("canonical recovery status %q: %v", status.State, err)
	}
	expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	for _, query := range []string{"key='instance_id'", "key='signing_key'", "max(sequence)"} {
		t.Run(query, func(t *testing.T) {
			_, err := readRecoveryStatus(ctx, interruptInstalledRecoveryRead{f.store.DB(), expired, query})
			backupCode(t, err, "backup_unavailable")
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("read deadline lost: %v", err)
			}
		})
	}
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE metadata SET value='unknown-instance' WHERE key='instance_id'`); err != nil {
		t.Fatal(err)
	}
	_, err = readRecoveryStatus(ctx, tx)
	backupCode(t, err, "backup_invalid")
}

func TestInstalledMetadataStampReadClassifiesOperationalFailure(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	cause := coordinationReadFailure(sqlite3.SQLITE_IOERR_READ)
	_, err := validateSchemaMode(ctx, failInstalledStampRead{f.store.DB(), cause}, false, false, true)
	backupCode(t, err, "backup_unavailable")
	if !errors.Is(err, cause) {
		t.Fatalf("schema inventory lost the read cause: %v", err)
	}
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE metadata SET value='not-a-version' WHERE key='schema:reviews'`); err != nil {
		t.Fatal(err)
	}
	_, err = validateSchemaMode(ctx, tx, false, false, true)
	backupCode(t, err, "backup_invalid")
}

func TestInstalledQueueWindowEpochAdmission(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := validateInstalledQueueWindowEpoch(ctx, tx); err != nil {
		t.Fatalf("canonical queue window epoch: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch','ordinary malformed epoch')
 ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		t.Fatal(err)
	}
	backupCode(t, validateInstalledQueueWindowEpoch(ctx, tx), "backup_invalid")
}

func TestRetainedReviewInventoryReportsFullStorage(t *testing.T) {
	cause := coordinationReadFailure(sqlite3.SQLITE_FULL)
	err := retainedReviewInventoryError(t.Context(), cause)
	backupCode(t, err, "backup_unavailable")
	if !strings.Contains(err.Error(), "ran out of writable storage") || !errors.Is(err, cause) {
		t.Fatalf("retained history lost full-storage classification or cause: %v", err)
	}
}

type failInstalledCatalogRead struct {
	sqlReader
	cause error
	query string
}

func (r failInstalledCatalogRead) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, r.query) {
		return nil, r.cause
	}
	return r.sqlReader.QueryContext(ctx, query, args...)
}

func TestInstalledCatalogAndRecoveryReadsPreserveOperationalCause(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	cause := coordinationReadFailure(sqlite3.SQLITE_IOERR_READ)
	for _, tc := range []struct {
		name   string
		reader sqlReader
		cause  error
	}{
		{"catalog query I/O", failInstalledCatalogRead{f.store.DB(), cause, "FROM sqlite_schema WHERE type='table' AND name NOT LIKE"}, cause},
		{"column catalog I/O", failInstalledCatalogRead{f.store.DB(), cause, "PRAGMA table_xinfo"}, cause},
		{"foreign-key catalog I/O", failInstalledCatalogRead{f.store.DB(), cause, "PRAGMA foreign_key_list"}, cause},
		{"version deadline", interruptInstalledRecoveryRead{f.store.DB(), expired, "PRAGMA user_version"}, context.DeadlineExceeded},
		{"recovery event deadline", interruptInstalledRecoveryRead{f.store.DB(), expired, "max(sequence)"}, context.DeadlineExceeded},
		{"review-order catalog deadline", interruptInstalledRecoveryRead{f.store.DB(), expired, "AND name='review_operations'"}, context.DeadlineExceeded},
		{"review-order intent stamp deadline", interruptInstalledRecoveryRead{f.store.DB(), expired, "key='schema:review_intent_rebindings'"}, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateSchemaMode(ctx, tc.reader, false, false, true)
			backupCode(t, err, "backup_unavailable")
			if !errors.Is(err, tc.cause) || ctx.Err() != nil {
				t.Fatalf("operational read cause lost: %v", err)
			}
		})
	}
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version=0"); err != nil {
		t.Fatal(err)
	}
	_, err = validateSchemaMode(ctx, tx, false, false, true)
	backupCode(t, err, "backup_invalid")
}

func TestReviewOrderInventoryPreservesScopedReadFailures(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	failed := sql.OpenDB(unavailableRecoveryCredentialConnector{})
	defer failed.Close()
	for _, tc := range []struct {
		query    string
		validate func(context.Context, sqlReader) error
	}{
		{"AND name='review_operations'", validateReviewOrderPhysicalSchema},
		{"key='schema:review_intent_rebindings'", validateReviewOrderPhysicalSchema},
		{"typeof(allow_out_of_order)", validateReviewOrderRows},
		{"typeof(override_file_limit)", validateReviewOrderRows},
	} {
		t.Run(tc.query, func(t *testing.T) {
			read := &recoveryCredentialReadFailure{sqlReader: f.store.DB(), query: tc.query, failed: failed}
			err := tc.validate(ctx, read)
			backupCode(t, err, "backup_unavailable")
			if !read.reached || ctx.Err() != nil || !errors.Is(err, driver.ErrBadConn) ||
				strings.Contains(err.Error(), driver.ErrBadConn.Error()) {
				t.Fatalf("review-order checks lost the scoped read failure: %v", err)
			}
		})
	}
}

type unavailableRecoveryCredentialConnector struct{}

func (c unavailableRecoveryCredentialConnector) Driver() driver.Driver { return c }
func (unavailableRecoveryCredentialConnector) Open(string) (driver.Conn, error) {
	return nil, driver.ErrBadConn
}
func (unavailableRecoveryCredentialConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, driver.ErrBadConn
}

type recoveryCredentialReadFailure struct {
	sqlReader
	query   string
	failed  *sql.DB
	reached bool
}

func (r *recoveryCredentialReadFailure) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, r.query) {
		r.reached = true
		return r.failed.QueryRowContext(ctx, query, args...)
	}
	return r.sqlReader.QueryRowContext(ctx, query, args...)
}

func TestInstalledRecoveryCredentialReadDistinguishesStorageFailureFromMissingData(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	failure := sql.OpenDB(unavailableRecoveryCredentialConnector{})
	defer failure.Close()
	const stamp = "2026-01-01T00:00:00Z"
	for _, tc := range []struct{ state, query string }{
		{"inactive", "count(*) FROM credentials WHERE revoked<>1"},
		{"coordination_active", "principal_id,token_sha256,is_admin,revoked FROM credentials"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			fields := map[string]string{
				"restore:state": tc.state, "restore:source_instance_id": core.NewID("instance"),
				"restore:bundle_id": core.NewID("backup"), "restore:snapshot_started_at": stamp,
				"restore:snapshot_finished_at": stamp, "restore:event_sequence": "0",
			}
			if tc.state == "coordination_active" {
				fields["restore:activation_credential_id"] = core.NewID("credential")
				fields["restore:activated_at"] = stamp
				fields["restore:provider_state"] = "held"
			}
			read := &recoveryCredentialReadFailure{sqlReader: f.store.DB(), query: tc.query, failed: failure}
			_, _, err := recoveryStatusFields(ctx, read, f.store.InstanceID(), fields, 0)
			backupCode(t, err, "backup_unavailable")
			if !read.reached || ctx.Err() != nil || !errors.Is(err, driver.ErrBadConn) ||
				strings.Contains(err.Error(), driver.ErrBadConn.Error()) {
				t.Fatalf("credential read classification did not sanitize and retain the live-context error: %v", err)
			}
			if tc.state == "coordination_active" {
				_, _, err = recoveryStatusFields(ctx, f.store.DB(), f.store.InstanceID(), fields, 0)
				backupCode(t, err, "backup_invalid")
				if !errors.Is(err, sql.ErrNoRows) {
					t.Fatal("missing selected credential did not remain invalid:", err)
				}
			}
		})
	}
}

func TestInstalledStartupRecoveryCredentialReadPreservesBadConnection(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const stamp = "2026-01-01T00:00:00Z"
	fields := map[string]string{
		"restore:state":               "coordination_active",
		"restore:source_instance_id":  core.NewID("instance"),
		"restore:bundle_id":           core.NewID("backup"),
		"restore:snapshot_started_at": stamp, "restore:snapshot_finished_at": stamp,
		"restore:event_sequence": "0", "restore:activation_credential_id": core.NewID("credential"),
		"restore:activated_at": stamp, "restore:provider_state": "held",
	}
	for k, v := range fields {
		if _, err := tx.ExecContext(ctx, "INSERT INTO metadata (key, value) VALUES (?,?)", k, v); err != nil {
			t.Fatal(err)
		}
	}
	db := sql.OpenDB(unavailableRecoveryCredentialConnector{})
	defer db.Close()
	read := &recoveryCredentialReadFailure{sqlReader: tx, query: "principal_id,token_sha256,is_admin,revoked FROM credentials", failed: db}
	_, err = validateSchemaMode(ctx, read, false, false, true)
	backupCode(t, err, "backup_unavailable")
	if !read.reached || !errors.Is(err, driver.ErrBadConn) || ctx.Err() != nil {
		t.Fatal("startup lost live-context failure", err)
	}
}

func TestInstalledWorkerSchemaDistinguishesIncompleteReadAndMismatch(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	_, err := validateSchemaMode(ctx, interruptInstalledRecoveryRead{f.store.DB(), expired, "name='workers'"},
		false, false, true)
	backupCode(t, err, "backup_unavailable")
	if ctx.Err() != nil {
		t.Fatal("catalog validation unexpectedly expired the whole operation")
	}
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DROP INDEX workers_project_name`); err != nil {
		t.Fatal(err)
	}
	_, err = validateSchemaMode(ctx, tx, false, false, true)
	backupCode(t, err, "backup_invalid")
}

func TestInstalledSnapshotPreservesFullStorageAndRejectsMismatch(t *testing.T) {
	cause := coordinationReadFailure(sqlite3.SQLITE_FULL)
	err := installedSnapshotInventoryError(t.Context(), cause)
	backupCode(t, err, "backup_unavailable")
	if !strings.Contains(err.Error(), "ran out of writable storage") || !errors.Is(err, cause) {
		t.Fatalf("installed snapshot lost full-storage classification: %v", err)
	}
	// Some validators use storage_unavailable to mean a confirmed inconsistency
	// at their own API boundary. Only recognized read failures are unavailable
	// to backup admission.
	factMismatch := core.Fail("storage_unavailable", "Stored snapshot facts are inconsistent.", 500)
	backupCode(t, installedSnapshotInventoryError(t.Context(), factMismatch), "backup_invalid")
}
