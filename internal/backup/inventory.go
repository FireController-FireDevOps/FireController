package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/adoptionholds"
	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/historycollect"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/FireController-FireDevOps/FireController/internal/tracking"
	sqlite3 "modernc.org/sqlite/lib"
)

const maxCLIExhaustionArtifactBytes int64 = reviewruntime.MaxCLIExhaustionArtifactBytes

var cliName = regexp.MustCompile(`^review_attempt_[0-9a-f]{32}\.json$`)
var hostedName = regexp.MustCompile(`^review_attempt_[0-9a-f]{32}-hosted-[0-9a-f]{64}\.json$`)

func artifactPath(path string) (string, int64, bool) {
	parts := strings.Split(path, "/")
	if len(parts) != 2 {
		return "", 0, false
	}
	switch parts[0] {
	case "cli-exhaustion-captures":
		if cliName.MatchString(parts[1]) {
			return strings.TrimSuffix(parts[1], ".json"), maxCLIExhaustionArtifactBytes, true
		}
	case "review-captures":
		if cliName.MatchString(parts[1]) {
			return strings.TrimSuffix(parts[1], ".json"), maxCLICaptureBytes, true
		}
	case "hosted-review-captures":
		if hostedName.MatchString(parts[1]) {
			return parts[1][:len("review_attempt_")+32], maxHostedCaptureBytes, true
		}
	}
	return "", 0, false
}

// Each managed-directory walk is bounded to maxArtifacts entries, including
// ignored temporary/unrelated names; the combined retained inventory has the
// same bound. Database bytes and artifact sums stream without a deployment cap.
func copyInventory(ctx context.Context, source, destination string) ([]Artifact, error) {
	items := make([]Artifact, 0)
	for _, name := range []string{"review-captures", "hosted-review-captures", "cli-exhaustion-captures"} {
		dir := filepath.Join(source, name)
		_, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || privateDirectory(dir, false) != nil {
			return nil, invalid()
		}
		f, err := os.Open(dir)
		if err != nil {
			return nil, unavailable()
		}
		entries := 0
		for {
			batch, e := f.ReadDir(512)
			if e != nil && e != io.EOF {
				f.Close()
				return nil, unavailable()
			}
			for _, entry := range batch {
				entries++
				if entries > maxArtifacts {
					f.Close()
					return nil, unavailable()
				}
				if err := checkContext(ctx); err != nil {
					f.Close()
					return nil, err
				}
				relative := name + "/" + entry.Name()
				_, limit, recognized := artifactPath(relative)
				if !recognized {
					continue
				}
				info, err := entry.Info()
				if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
					f.Close()
					return nil, invalid()
				}
				if len(items) >= maxArtifacts {
					f.Close()
					return nil, invalid()
				}
				if privateDirectory(filepath.Join(destination, name), true) != nil {
					f.Close()
					return nil, invalid()
				}
				a, err := copyPrivate(ctx, filepath.Join(dir, entry.Name()), filepath.Join(destination, name, entry.Name()), limit)
				if err != nil {
					f.Close()
					return nil, err
				}
				a.Path = relative
				if name == "hosted-review-captures" && !strings.HasSuffix(relative, "-"+a.SHA256+".json") {
					f.Close()
					return nil, invalid()
				}
				items = append(items, a)
			}
			if e == io.EOF {
				break
			}
		}
		f.Close()
		if len(items) > 0 {
			if _, err := os.Lstat(filepath.Join(destination, name)); err == nil {
				if err = syncDirectory(filepath.Join(destination, name)); err != nil {
					return nil, err
				}
			}
		}
	}
	return items, nil
}
func checkBundleFiles(ctx context.Context, root string, expected map[string]bool) error {
	directory, err := os.Open(root)
	if err != nil {
		return unavailable()
	}
	var entries []os.DirEntry
	for {
		batch, e := directory.ReadDir(7)
		entries = append(entries, batch...)
		if len(entries) > 6 {
			directory.Close()
			return invalid()
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			directory.Close()
			return unavailable()
		}
		if stop := checkContext(ctx); stop != nil {
			directory.Close()
			return stop
		}
	}
	directory.Close()
	found := map[string]bool{}
	for _, entry := range entries {
		if stop := checkContext(ctx); stop != nil {
			return stop
		}
		name := entry.Name()
		if name == "review-captures" || name == "hosted-review-captures" || name == "cli-exhaustion-captures" {
			dir := filepath.Join(root, name)
			if privateDirectory(dir, false) != nil {
				return invalid()
			}
			f, err := os.Open(dir)
			if err != nil {
				return unavailable()
			}
			count := 0
			for {
				batch, e := f.ReadDir(512)
				if e != nil && e != io.EOF {
					f.Close()
					return unavailable()
				}
				for _, child := range batch {
					count++
					if count > maxArtifacts {
						f.Close()
						return invalid()
					}
					if stop := checkContext(ctx); stop != nil {
						f.Close()
						return stop
					}
					relative := name + "/" + child.Name()
					if !expected[relative] {
						f.Close()
						return invalid()
					}
					if _, err = privateFile(filepath.Join(dir, child.Name())); err != nil {
						f.Close()
						return err
					}
					found[relative] = true
				}
				if e == io.EOF {
					break
				}
			}
			f.Close()
		} else {
			if !expected[name] {
				return invalid()
			}
			if _, err = privateFile(filepath.Join(root, name)); err != nil {
				return err
			}
			found[name] = true
		}
	}
	for path := range expected {
		if !found[path] {
			return invalid()
		}
	}
	return nil
}

type sqlReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// ValidateStartupCatalog checks the physical catalog used by the daemon.
// Backup admission independently checks the entire archive inventory.
func ValidateStartupCatalog(ctx context.Context, store *core.Store) error {
	tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	defer tx.Rollback()
	if _, err := validateSchema(ctx, tx, false); err != nil {
		if err := ctx.Err(); err != nil {
			return core.NormalizeStorageError(err)
		}
		var failure *core.Error
		if errors.As(err, &failure) && failure.Code == "backup_unavailable" {
			return err
		}
		return core.Fail("schema_invalid", "The daemon storage catalog does not match the current schema.", 500)
	}
	return nil
}

// validateSchema accepts only the schema a new database gets: the same tables,
// indexes, views and triggers, and the same domain versions. It then checks the
// rows that the schema alone cannot constrain.
func validateSchema(ctx context.Context, db sqlReader, allowInactive bool) (map[string]int, error) {
	versions, err := readValidSchema(ctx, db, allowInactive)
	return versions, ownedSchemaReadError(ctx, db, err)
}

// validateCatalog returns the schema version of every installed domain.
func validateCatalog(ctx context.Context, db sqlReader) (map[string]int, error) {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return nil, classifySchemaInventoryRead(ctx, err)
	}
	if version != core.SchemaVersion {
		return nil, invalid()
	}
	versions, err := readDomainVersions(ctx, db)
	if err != nil {
		return nil, err
	}
	want := core.BaselineDomainVersions()
	// The restore history is added by the first restore.
	if versions[core.RestoreHistoryDomain] != 0 {
		want[core.RestoreHistoryDomain] = 1
	}
	if !maps.Equal(versions, want) {
		return nil, invalid()
	}
	matches, err := core.MatchesBaselineSchema(ctx, db)
	if err != nil {
		return nil, classifySchemaInventoryRead(ctx, err)
	}
	if !matches {
		return nil, invalid()
	}
	return versions, nil
}

func readDomainVersions(ctx context.Context, db sqlReader) (map[string]int, error) {
	rows, err := db.QueryContext(ctx, `SELECT CASE WHEN length(CAST(key AS BLOB))<=128 THEN key END,CASE WHEN length(CAST(value AS BLOB))<=4096 THEN value END FROM metadata WHERE key LIKE 'schema:%' LIMIT 129`)
	if err != nil {
		return nil, classifySchemaInventoryRead(ctx, err)
	}
	defer rows.Close()
	versions := map[string]int{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, classifySchemaInventoryRead(ctx, err)
		}
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 || strconv.Itoa(n) != value || len(versions) >= 128 || !strings.HasPrefix(key, "schema:") {
			return nil, invalid()
		}
		versions[strings.TrimPrefix(key, "schema:")] = n
	}
	if err := rows.Err(); err != nil {
		return nil, classifySchemaInventoryRead(ctx, err)
	}
	return versions, nil
}

func readValidSchema(ctx context.Context, db sqlReader, allowInactive bool) (map[string]int, error) {
	versions, err := validateCatalog(ctx, db)
	if err != nil {
		return nil, err
	}
	if err := validateProjectHandleRows(ctx, db); err != nil {
		return nil, err
	}
	// Triggers constrain new bindings, not rows written before a restore.
	var invalidBindings bool
	if err := db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM connector_credentials b JOIN credentials c ON c.id=b.credential_id WHERE c.is_admin<>0)
		OR EXISTS(SELECT 1 FROM connector_credentials b WHERE b.worker_id<>'*' AND NOT EXISTS(
			SELECT 1 FROM workers w WHERE w.project_id=b.project_id AND w.id=b.worker_id))
		OR EXISTS(SELECT 1 FROM connector_credentials GROUP BY credential_id HAVING count(DISTINCT project_id)>?)
		OR EXISTS(SELECT 1 FROM connector_credentials GROUP BY credential_id,project_id
			HAVING count(*)>? OR (count(*)>1 AND max(worker_id='*')=1))`, core.MaxConnectorProjects, core.MaxConnectorWorkers).Scan(&invalidBindings); err != nil || invalidBindings {
		return nil, snapshotReadError(ctx, db, err, invalid())
	}
	if err := validateRetentionMetadata(ctx, db); err != nil {
		return nil, err
	}
	if err := validateReservationRows(ctx, db); err != nil {
		return nil, err
	}
	var empty int
	err = db.QueryRowContext(ctx, `SELECT 1 FROM receipts WHERE instance_id='' LIMIT 1`).Scan(&empty)
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, snapshotReadError(ctx, db, err, invalid())
	}
	if err := presentation.ValidateActiveWorkerDisplayRows(ctx, db); err != nil {
		return nil, validatedSchemaTransactionError(ctx, db, err)
	}
	if err := inbox.ValidateNativeWorkerHandlingBoundary(ctx, db); err != nil {
		return nil, inboxBoundaryError(ctx, err)
	}
	if err := inbox.ValidateWorkerCreationBoundary(ctx, db); err != nil {
		return nil, inboxBoundaryError(ctx, err)
	}
	status, err := readRecoveryStatus(ctx, db)
	if err != nil {
		return nil, err
	}
	if status.State == "inactive" && !allowInactive {
		return nil, invalid()
	}
	return versions, nil
}

// An owned schema transaction can prove a stopped read from the original SQL
// result, not from the public category or a context error added for diagnostics.
// Keep the original safe classification and cause even when recording a stop.
func ownedSchemaReadError(ctx context.Context, db sqlReader, err error) error {
	failure, readFailed := err.(*schemaInventoryReadFailure)
	_, owned := db.(*sql.Tx)
	if !owned || !readFailed || backupphase.ContextStop(ctx) == backupphase.NoStop {
		return err
	}
	observed := managedTransactionReadError(ctx, db, failure.readCause)
	if stop := backupphase.RecordedStop(observed); stop != backupphase.NoStop {
		return stop.With(err)
	}
	return err
}

// ValidateSource is a read-only preflight for operator commands before core.Open.
// Unlike immutable snapshots, a live source must read its current WAL.
func ValidateSource(ctx context.Context, dataDir string) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(dataDir) == "" || privateDirectory(dataDir, false) != nil {
		return invalid()
	}
	if err := CheckDataDirectory(dataDir); err != nil {
		return err
	}
	db, err := openDatabase(ctx, filepath.Join(dataDir, "firecontroller.sqlite"), false)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return retentionReadError(ctx, err)
	}
	defer tx.Rollback()
	versions, err := validateSchema(ctx, tx, false)
	if err != nil {
		return err
	}
	// Source preflight does not admit the historical stored-selection v17
	// lineage. Every admitted Reviews v17 or later snapshot derives Delivery.
	if err := validateDeliverySnapshotLinkInventory(ctx, tx); err != nil {
		return err
	}
	if err := validateExternalHostedIdentityContent(ctx, tx); err != nil {
		return err
	}
	if err = validateReviewOperationalProofSnapshot(ctx, tx); err != nil {
		return err
	}
	var identity, key string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='instance_id'`).Scan(&identity); err != nil {
		return validationReadError(ctx, err)
	}
	if !instanceID.MatchString(identity) {
		return invalid()
	}
	if err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='signing_key'`).Scan(&key); err != nil {
		return validationReadError(ctx, err)
	}
	if !digest.MatchString(key) {
		return invalid()
	}
	return nil
}

func validateDeliverySnapshotLinkInventory(ctx context.Context, db reviews.HistoryQuery) error {
	err := reviews.ValidateDeliverySnapshotLinks(ctx, db)
	if errors.Is(err, reviews.ErrQueueMembershipInconsistent) {
		return invalid()
	}
	if err != nil {
		return unavailable()
	}
	return nil
}

func validateExternalHostedIdentityContent(ctx context.Context, db reviews.HistoryQuery) error {
	if err := reviews.ValidateExternalHostedIdentitySnapshot(ctx, db); err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	return nil
}

// Operational proof belongs to the current review history catalog.
func validateReviewOperationalProofSnapshot(ctx context.Context, db reviews.HistoryQuery) error {
	if err := reviews.ValidateOperationalProofHistory(ctx, db); err != nil {
		// The validator uses the stored-review error for invalid proof
		// bodies, but preserves SQL read errors as storage failures.
		var stored *core.Error
		fallback := unavailable()
		if errors.As(err, &stored) && stored.Code == "storage_unavailable" {
			fallback = invalid()
		}
		return snapshotReadError(ctx, db, err, fallback)
	}
	return validateReviewFixedCounts(ctx, db)
}

func validateReviewFixedCounts(ctx context.Context, db reviews.HistoryQuery) error {
	// Reconcile each retained run revision with its own finding revisions.
	// The child version key bounds the lookup; observe at most one excess
	// finding beyond the supported 100 per run.
	var exact bool
	err := db.QueryRowContext(ctx, `SELECT NOT EXISTS (
		SELECT 1 FROM review_run_versions r
		WHERE typeof(r.fixed)<>'integer' OR r.fixed IS NOT (
			SELECT CASE WHEN count(*)>100 THEN -1 ELSE COALESCE(sum(is_fixed),0) END
			FROM (SELECT (f.fix_sha<>'' OR f.operational_proof_json<>'null') AS is_fixed
				FROM review_finding_versions f WHERE f.project_id=r.project_id
				AND f.run_id=r.id AND f.run_version_revision=r.version_revision LIMIT 101)
		))`).Scan(&exact)
	if err != nil {
		return classifySchemaInventoryRead(ctx, err)
	}
	if !exact {
		return invalid()
	}
	return nil
}

func validateSnapshot(ctx context.Context, dataDir string, m Manifest) error {
	return validateSnapshotContent(ctx, dataDir, m, false)
}

// allowInactive is solely for Restore's post-transaction validation after its
// own exact inactive-marker/new-identity/revocation verification.
func validateSnapshotRecoveryHeadroom(ctx context.Context, db sqlReader) error {
	status, err := readRecoveryStatus(ctx, db)
	if err != nil {
		return err
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM restore_history`).Scan(&count); err != nil {
		return classifySchemaInventoryRead(ctx, err)
	}
	if status.State == "coordination_active" && count >= maxRecoveryGenerations {
		return invalid()
	}
	return nil
}

func validateSnapshotContent(ctx context.Context, dataDir string, m Manifest, allowInactive bool) (resultErr error) {
	diagnostics := beginValidationDiagnostics(ctx)
	defer func() { diagnostics.finish(resultErr) }()
	db, err := openSnapshot(ctx, filepath.Join(dataDir, "firecontroller.sqlite"))
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return retentionReadError(ctx, err)
	}
	defer tx.Rollback()
	diagnostics.next(validationSchema)
	if err := checkContext(ctx); err != nil {
		return err
	}
	versions, err := validateSchema(ctx, tx, allowInactive)
	if err != nil {
		return err
	}
	diagnostics.next(validationAdministration)
	// Published source bundles must leave room to archive their active source.
	// Live preflight/status/startup keep accepting a valid bounded history.
	if !allowInactive && versions["recovery_history"] != 0 {
		if err := validateSnapshotRecoveryHeadroom(ctx, tx); err != nil {
			return err
		}
	}
	if err := validateAdministrationContent(ctx, tx); err != nil {
		return err
	}
	if err := historycollect.ValidateSnapshot(ctx, tx); err != nil {
		return historyCollectionInventoryError(ctx, err)
	}
	if err := coordimport.ValidateSnapshot(ctx, tx); err != nil {
		return coordinationImportInventoryError(ctx, err)
	}
	if err := validateSnapshotMetadata(ctx, tx, m); err != nil {
		return err
	}
	diagnostics.next(validationIntegrity)
	if err := checkContext(ctx); err != nil {
		return err
	}
	integrity, err := tx.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	n := 0
	for integrity.Next() {
		var result string
		if err := integrity.Scan(&result); err != nil {
			integrity.Close()
			return snapshotReadError(ctx, tx, err, invalid())
		}
		if result != "ok" {
			integrity.Close()
			return invalid()
		}
		n++
		if n > 1 {
			integrity.Close()
			return invalid()
		}
	}
	err = integrity.Err()
	integrity.Close()
	if err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if n != 1 {
		return invalid()
	}
	diagnostics.next(validationForeignKeys)
	if err := checkContext(ctx); err != nil {
		return err
	}
	foreign, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	bad := foreign.Next()
	err = foreign.Err()
	foreign.Close()
	if bad {
		return invalid()
	}
	if err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationReviewHistory)
	for _, validate := range []func(context.Context, reviews.HistoryQuery) error{
		reviews.ValidateHistoryReferences, reviews.ValidateCurrentSummaries, reviews.ValidateCurrentRunOrder,
		reviews.ValidatePullMetadataHistory, reviews.ValidateAttemptReasonsHistory, reviews.ValidateExternalHostedFrontiers,
		reviews.ValidateReviewSizeCompletion, reviews.ValidateReviewTopologyHistory,
	} {
		if err = validate(ctx, tx); err != nil {
			return retainedReviewTransactionError(ctx, tx, err)
		}
	}

	if err := validateExternalHostedIdentityContent(ctx, tx); err != nil {
		return err
	}
	if err = validateReviewOperationalProofSnapshot(ctx, tx); err != nil {
		return err
	}
	if err = reviews.ValidateActiveQueueProjectionImage(ctx, tx, false); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}

	if err = reviews.ValidateActivityIndex(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	// The v16 predecessor already writes independent run ordering.
	// Topology installation does not authorize or change that witness.
	if err = reviews.ValidateRunOrderBasis(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = reviews.ValidateCurrentNonworkerFront(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = validateHostedRequestTimes(ctx, tx); err != nil {
		return err
	}
	// Startup rejects an orphan epoch even with no cache stamp. Inspection
	// and restore must use the same rule and still allow both to be absent.
	if err = reviews.ValidateQueueWindowCacheEpoch(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = reviews.ValidateNotificationPreferences(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}

	diagnostics.next(validationProjectsJobs)
	if err = validateJobsOwnedRows(ctx, tx); err != nil {
		return err
	}
	if err = jobs.ValidateNotesSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := inbox.ValidateSnapshot(ctx, tx); err != nil {
		fallback := invalid()
		if errors.Is(err, inbox.ErrSnapshotReadUnavailable) {
			fallback = unavailable()
		}
		return snapshotReadError(ctx, tx, err, fallback)
	}
	if err := inbox.ValidateAttentionSnapshot(ctx, tx); err != nil {
		return retainedReviewTransactionError(ctx, tx, err)
	}
	if err = projectmap.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = opvars.ValidateSnapshot(ctx, tx); err != nil {
		fallback := invalid()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || inbox.IsSnapshotReadUnavailable(err) {
			fallback = unavailable()
		}
		return snapshotReadError(ctx, tx, err, fallback)
	}
	if err = tracking.ValidateSnapshot(ctx, tx); err != nil {
		fallback := invalid()
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || inbox.IsSnapshotReadUnavailable(err) {
			fallback = unavailable()
		}
		return snapshotReadError(ctx, tx, err, fallback)
	}
	if err = presentation.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = publicsite.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationExecutionControls)
	if err := reviewexec.ValidateAllowanceSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := reviewexec.ValidateOperationWaitsSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationReviewOrder)
	if err := validateReviewOrderRows(ctx, tx); err != nil {
		return err
	}
	diagnostics.next(validationArtifactReferences)
	refs := map[string]Artifact{}
	for _, a := range m.Artifacts {
		refs[a.Path] = a
		// Negative allowance artifacts precede SQL retention and survive without
		// a worktree. Inventory all of them, not only SQL-referenced records.
		if strings.HasPrefix(a.Path, "cli-exhaustion-captures/") {
			if err := validateCLIExhaustionArtifact(ctx, dataDir, a); err != nil {
				return err
			}
		}
	}
	released := captureReleases{
		ctx: ctx,
		db:  tx,
	}
	for _, owner := range []struct {
		domain   string
		validate func(context.Context, sqlReader) error
	}{
		{reviewexec.HostedReplyWaitDomain, validateHostedReplyWaits},
		{reviewexec.HostedCaptureReleaseDomain, func(ctx context.Context, db sqlReader) error {
			return releasedHostedCaptures(ctx, db)
		}},
		{reviewexec.CLICaptureReleaseDomain, releasedCLICaptures},
		{reviewexec.HostedObservationPruneDomain, prunedHostedObservations},
		{reviewexec.HostedUnreadReleaseDomain, releasedUnreadHosted},
	} {
		if err := owner.validate(ctx, tx); err != nil {
			return err
		}
	}
	if err = validateEvidenceReferences(ctx, tx, refs, released); err != nil {
		return err
	}
	if err = validateCLIEvidenceRecoveryReferences(ctx, tx); err != nil {
		return err
	}
	if err = validateObservationReferences(ctx, tx, refs, released); err != nil {
		return err
	}
	diagnostics.next(validationComparisonProofs)
	if err = reviewexec.ValidateComparisonProofs(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationAdoptionObligations)
	if err = adoptionholds.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationFronts)
	if err = reviewexec.ValidateFrontSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = reviewexec.ValidateSourceRefusalsSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := reviewexec.ValidateReviewApplicability(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := reviewexec.ValidateActivityEvidenceSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := reviewexec.ValidateHostedSubmissionEvidenceSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := validateDeliverySnapshotLinkInventory(ctx, tx); err != nil {
		return err
	}
	if err := validateQueueMembershipInventory(ctx, tx); err != nil {
		return err
	}
	// Even a database without this optional ledger must not claim a
	// retry in its existing execution history.
	if err := reviewexec.ValidateSourceRetriesSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	for _, item := range []struct {
		domain   string
		validate func(context.Context, *sql.Tx) error
	}{
		{"review_selection_decision_history", reviewexec.ValidateDecisionHistorySnapshot},
		{"review_hosted_continuations", func(ctx context.Context, tx *sql.Tx) error {
			return reviewexec.ValidateHostedContinuationsSnapshotForCatalog(ctx, tx, true)
		}},
		{"review_scheduling", reviewexec.ValidateSchedulingSnapshot},
		{"review_queue_priority", reviews.ValidateQueuePrioritySnapshot},
	} {
		if err := item.validate(ctx, tx); err != nil {
			return snapshotReadError(ctx, tx, err, invalid())
		}
	}
	if err := reviewexec.ValidateIntentRebindingSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationSelection)
	if err = reviewexec.ValidateSelectionSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationRounds)
	if err = reviewexec.ValidateRoundSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationRoutePolicy)
	if err = reviewexec.ValidateRoutePolicyFacts(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	return checkContext(ctx)
}

// A snapshot-owned transaction uses its context. Only its exact ErrTxDone
// with a stopped context can establish the automatic-rollback race; mixed
// errors and independent failures, including known mismatches (err == nil),
// keep their original fallback.
func snapshotReadError(ctx context.Context, db sqlReader, err, fallback error) error {
	observed := managedTransactionReadError(ctx, db, err)
	if backupphase.RecordedStop(observed) != backupphase.NoStop {
		return observed
	}
	return fallback
}

// validateSnapshotMetadata checks the exact retained identity and sequence
// inside the snapshot's owned transaction.
func validateSnapshotMetadata(ctx context.Context, tx *sql.Tx, m Manifest) error {
	var identity, key string
	var sequence int64
	if err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='instance_id'`).Scan(&identity); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if identity != m.SourceInstanceID || !instanceID.MatchString(identity) {
		return invalid()
	}
	if err := tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='signing_key'`).Scan(&key); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if !digest.MatchString(key) {
		return invalid()
	}
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(sequence),0) FROM events`).Scan(&sequence); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if sequence != m.EventSequence {
		return invalid()
	}
	return nil
}

// validateCaptureReference treats an archived artifact as authoritative when
// present. A validated release can explain only the absence of that artifact.
func validateCaptureReference(ctx context.Context, refs map[string]Artifact, attempt, captureID, hash string, size int64, hosted bool, lookupRelease func() (bool, error)) error {
	if !attemptID.MatchString(attempt) || !digest.MatchString(hash) || captureID != "review_capture_"+hash[:32] || size <= 0 {
		return invalid()
	}
	path := "review-captures/" + attempt + ".json"
	limit := maxCLICaptureBytes
	if hosted {
		path = "hosted-review-captures/" + attempt + "-hosted-" + hash + ".json"
		limit = maxHostedCaptureBytes
	}
	if size > limit {
		return invalid()
	}
	if a, present := refs[path]; present {
		if a.SHA256 != hash || a.Bytes != size {
			return invalid()
		}
		return nil
	}
	found, err := lookupRelease()
	if err != nil {
		return retainedReviewInventoryError(ctx, err)
	}
	if !found {
		return invalid()
	}
	return nil
}

// releasedHostedCaptures lists captures deliberately removed by retention:
// a completed attempt's superseded, non-evidence observation, or any capture of
// a finished attempt released at least the retention period after its last
// transition. Any other release invalidates the snapshot.
func releasedHostedCaptures(ctx context.Context, db sqlReader) error {
	var bad bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_capture_releases r
JOIN review_hosted_observations o ON o.attempt_id=r.attempt_id AND o.capture_sha256=r.capture_sha256
LEFT JOIN review_execution_attempts a ON a.id=r.attempt_id
LEFT JOIN review_execution_evidence e ON e.attempt_id=r.attempt_id
WHERE NOT COALESCE(`+reviewexec.HostedCaptureReleaseValidSQL(true)+`,0))`).Scan(&bad); err != nil {
		return retainedReviewTransactionError(ctx, db, err)
	}
	if bad {
		return invalid()
	}
	return nil
}

// prunedHostedObservations checks every retention marker: a finished attempt
// whose observations up to pruned_through are gone and whose journal resumes at
// the next position. Any other marker invalidates the snapshot.
// Validate the clocks shared by SQLite scheduling and the Go wait projection,
// and the immutable Hosted operation and attempt identities copied by adoption.
func validateHostedReplyWaits(ctx context.Context, db sqlReader) error {
	rows, err := db.QueryContext(ctx, `SELECT w.next_check_at,w.deadline_at,w.updated_at,
		COALESCE(o.channel='hosted' AND o.project_id=w.project_id AND o.pull_number=w.pull_number
			AND o.head_sha=w.head_sha AND o.capability_fingerprint=w.capability_fingerprint
			AND a.operation_id=w.operation_id AND a.project_id=w.project_id
			AND typeof(w.generation)='integer' AND w.generation BETWEEN 0 AND ?
			AND julianday(w.next_check_at) IS NOT NULL AND julianday(w.deadline_at) IS NOT NULL
			AND julianday(w.updated_at) IS NOT NULL,0)
		FROM review_hosted_reply_waits w LEFT JOIN review_operations o ON o.id=w.operation_id
		LEFT JOIN review_execution_attempts a ON a.id=w.attempt_id`, reviewexec.MaxRetainedHostedReplyWaitGeneration)
	if err != nil {
		return retainedReviewTransactionError(ctx, db, err)
	}
	defer rows.Close()
	for rows.Next() {
		var next, deadline, updated string
		var valid bool
		if err := rows.Scan(&next, &deadline, &updated, &valid); err != nil {
			return retainedReviewTransactionError(ctx, db, err)
		}
		n, ne := time.Parse(time.RFC3339Nano, next)
		d, de := time.Parse(time.RFC3339Nano, deadline)
		u, ue := time.Parse(time.RFC3339Nano, updated)
		if !valid || ne != nil || de != nil || ue != nil || n.IsZero() || d.IsZero() || u.IsZero() || n.After(d) {
			return invalid()
		}
	}
	if err := rows.Err(); err != nil {
		return retainedReviewTransactionError(ctx, db, err)
	}
	return nil
}

func prunedHostedObservations(ctx context.Context, db sqlReader) error {
	var bad bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_observation_prunes p
LEFT JOIN review_execution_attempts a ON a.id=p.attempt_id
WHERE NOT COALESCE(`+reviewexec.HostedObservationPruneValidSQL+`,0))`).Scan(&bad); err != nil {
		return retainedReviewTransactionError(ctx, db, err)
	}
	if bad {
		return invalid()
	}
	return nil
}

// releasedUnreadHosted checks that every unread-review release names the
// failed (or later recovered) Hosted operation of its attempt.
func releasedUnreadHosted(ctx context.Context, db sqlReader) error {
	var bad bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_unread_releases r
LEFT JOIN review_operations o ON o.id=r.operation_id
WHERE NOT COALESCE(`+reviewexec.HostedUnreadReleaseValidSQL+`,0))`).Scan(&bad); err != nil {
		return retainedReviewTransactionError(ctx, db, err)
	}
	if bad {
		return invalid()
	}
	return nil
}

// captureReleases answers whether one capture was released, by indexed lookup.
// Release rows grow with review history, so they are never loaded into memory.
type captureReleases struct {
	ctx context.Context
	db  sqlReader
}

func (r captureReleases) hosted(attempt, hash string) (bool, error) {
	var found bool
	err := r.db.QueryRowContext(r.ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_capture_releases WHERE attempt_id=? AND capture_sha256=?)`, attempt, hash).Scan(&found)
	return found, err
}

func (r captureReleases) cli(attempt string) (bool, error) {
	var found bool
	err := r.db.QueryRowContext(r.ctx, `SELECT EXISTS(SELECT 1 FROM review_cli_capture_releases WHERE attempt_id=?)`, attempt).Scan(&found)
	return found, err
}

// releasedCLICaptures checks that every CLI release is valid: a finished
// attempt released at least the retention period after its last transition.
func releasedCLICaptures(ctx context.Context, db sqlReader) error {
	var bad bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_cli_capture_releases r
LEFT JOIN review_execution_attempts a ON a.id=r.attempt_id
WHERE NOT COALESCE(`+reviewexec.CLICaptureReleaseValidSQL+`,0))`).Scan(&bad); err != nil {
		return retainedReviewTransactionError(ctx, db, err)
	}
	if bad {
		return invalid()
	}
	return nil
}

// Preserve automatic rollback provenance only at the owned transaction read
// boundary; the general classifier still owns independent storage failures.
func retainedReviewTransactionError(ctx context.Context, db sqlReader, err error) error {
	observed := managedTransactionReadError(ctx, db, err)
	if backupphase.RecordedStop(observed) != backupphase.NoStop {
		return observed
	}
	return retainedReviewInventoryError(ctx, err)
}

func retainedReviewInventoryError(ctx context.Context, err error) error {
	// A concurrent stop does not explain a failed read. Keep only
	// positively observed interruption provenance.
	if stopped := observedReadInterruption(ctx, err); stopped != nil {
		return stopped
	}
	var sqliteError interface{ Code() int }
	if errors.As(err, &sqliteError) && sqliteError.Code()&255 == sqlite3.SQLITE_FULL {
		return &schemaInventoryReadFailure{
			classification: core.Fail("backup_unavailable", "SQLite ran out of writable storage while checking retained review history.", 500),
			cause:          err,
		}
	}
	if inbox.IsSnapshotReadUnavailable(err) ||
		errors.Is(err, sql.ErrTxDone) || errors.Is(err, driver.ErrBadConn) {
		return unavailable()
	}
	return invalid()
}

func validateEvidenceReferences(ctx context.Context, db sqlReader, refs map[string]Artifact, released captureReleases) error {
	if stop := checkContext(ctx); stop != nil {
		return stop
	}
	rows, err := db.QueryContext(ctx, `SELECT id,project_id,attempt_id,operation_id,CASE WHEN length(CAST(body_json AS BLOB))<=2105344 THEN body_json ELSE NULL END,fingerprint FROM review_execution_evidence`)
	if err != nil {
		return validationReadError(ctx, err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		if count > maxArtifacts {
			return invalid()
		}
		if stop := checkContext(ctx); stop != nil {
			return stop
		}
		var id, project, attempt, operation, fingerprint string
		var body sql.NullString
		if err := rows.Scan(&id, &project, &attempt, &operation, &body, &fingerprint); err != nil {
			return validationReadError(ctx, err)
		}
		if !body.Valid {
			return invalid()
		}
		var evidence reviewexec.ReviewEvidence
		if strictjson.Decode([]byte(body.String), &evidence) != nil {
			return invalid()
		}
		encoded, e := json.Marshal(evidence)
		if e != nil || string(encoded) != body.String || evidence.ID != id || evidence.ProjectID != project || evidence.AttemptID != attempt || evidence.OperationID != operation {
			return invalid()
		}
		capture := evidence.Capture
		if reviewexec.ValidateRetainedReviewCapture(capture) != nil {
			return invalid()
		}
		owned, e := json.Marshal(capture)
		if e != nil {
			return invalid()
		}
		hash := sha256.Sum256(owned)
		if !digest.MatchString(fingerprint) || hex.EncodeToString(hash[:]) != fingerprint {
			return invalid()
		}
		hosted := capture.Hosted != nil
		if err := validateCaptureReference(ctx, refs, attempt, capture.CaptureID, capture.CaptureSHA256, capture.CaptureBytes, hosted, func() (bool, error) {
			if hosted {
				return released.hosted(attempt, capture.CaptureSHA256)
			}
			return released.cli(attempt)
		}); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return validationReadError(ctx, err)
	}
	return nil
}

// Current evidence has already been checked by validateEvidenceReferences.
// The recovery descriptor and archive must agree in both directions.
func validateCLIEvidenceRecoveryReferences(ctx context.Context, db sqlReader) error {
	rows, err := db.QueryContext(ctx, `SELECT
 CASE WHEN typeof(a.original_fingerprint)='text' AND length(a.original_fingerprint)=64 THEN a.original_fingerprint END,
 CASE WHEN typeof(a.recovered_at)='text' AND length(a.recovered_at)<=64 THEN a.recovered_at END,
 CASE WHEN typeof(a.original_body_json)='text' AND octet_length(a.original_body_json)<=2105344 THEN a.original_body_json END,
 CASE WHEN typeof(e.body_json)='text' AND octet_length(e.body_json)<=2105344 THEN e.body_json END,
 e.id IS NOT NULL AND a.recovered_fingerprint IS e.fingerprint
    AND a.original_fingerprint IS NOT e.fingerprint
    AND a.original_fingerprint IS json_extract(e.body_json,'$.recovery.prior_fingerprint')
    AND a.recovered_at IS json_extract(e.body_json,'$.recovery.recovered_at')
    AND json_extract(e.body_json,'$.recovery.reason') IS 'cli_capture_reparsed'
    AND json_type(e.body_json,'$.capture.hosted') IS NULL
 FROM review_cli_evidence_recovery a
 LEFT JOIN review_execution_evidence e ON e.id=a.evidence_id AND e.project_id=a.project_id`)
	if err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	defer rows.Close()
	for rows.Next() {
		var original, at string
		var archived, currentBody sql.NullString
		var matches bool
		var current reviewexec.ReviewEvidence
		if err := rows.Scan(&original, &at, &archived, &currentBody, &matches); err != nil {
			return snapshotReadError(ctx, db, err, invalid())
		}
		if !matches || !digest.MatchString(original) ||
			!archived.Valid || !currentBody.Valid || json.Unmarshal([]byte(currentBody.String), &current) != nil ||
			reviewexec.ValidateCLIProjectionArchive(archived.String, original, current) != nil {
			return invalid()
		}
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil || t.IsZero() {
			return invalid()
		}
	}
	if err := rows.Err(); err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	if err := rows.Close(); err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	var inconsistent bool
	if err = db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_execution_evidence e
 LEFT JOIN review_cli_evidence_recovery a ON a.evidence_id=e.id AND a.project_id=e.project_id
 WHERE json_type(e.body_json,'$.recovery') IS 'object' AND a.evidence_id IS NULL)`).Scan(&inconsistent); err != nil || inconsistent {
		return snapshotReadError(ctx, db, err, invalid())
	}
	return nil
}

func validateObservationReferences(ctx context.Context, db sqlReader, refs map[string]Artifact, released captureReleases) error {
	if stop := checkContext(ctx); stop != nil {
		return stop
	}
	rows, err := db.QueryContext(ctx, `SELECT id,project_id,attempt_id,operation_id,position,capture_sha256,capture_bytes,CASE WHEN length(CAST(body_json AS BLOB))<=24576 THEN body_json ELSE NULL END FROM review_hosted_observations`)
	if err != nil {
		return validationReadError(ctx, err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		if count > maxArtifacts {
			return invalid()
		}
		if stop := checkContext(ctx); stop != nil {
			return stop
		}
		var id, project, attempt, operation, hash string
		var position, size int64
		var body sql.NullString
		if err := rows.Scan(&id, &project, &attempt, &operation, &position, &hash, &size, &body); err != nil {
			return validationReadError(ctx, err)
		}
		if !body.Valid {
			return invalid()
		}
		var observation reviewexec.HostedObservation
		if strictjson.Decode([]byte(body.String), &observation) != nil {
			return invalid()
		}
		encoded, e := json.Marshal(observation)
		if e != nil || string(encoded) != body.String || observation.ID != id || observation.ProjectID != project || observation.AttemptID != attempt || observation.OperationID != operation || observation.Position != position || position < 1 || position > 200 || observation.Input.CaptureSHA256 != hash || observation.Input.CaptureBytes != size {
			return invalid()
		}
		if err := validateCaptureReference(ctx, refs, attempt, observation.Input.CaptureID, hash, size, true, func() (bool, error) {
			return released.hosted(attempt, hash)
		}); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return validationReadError(ctx, err)
	}
	return nil
}

func validateAdministrationContent(ctx context.Context, db sqlReader) error {
	var bad int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM grants WHERE typeof(can_manage)<>'integer' OR can_manage NOT IN (0,1) OR (can_manage=1 AND (can_read<>1 OR can_write<>1))`).Scan(&bad); err != nil {
		return administrationReadError(ctx, db, err, invalid())
	}
	if bad != 0 {
		return invalid()
	}
	if err := core.ValidateWorkerRetirementsSnapshot(ctx, db); err != nil {
		return administrationReadError(ctx, db, err, invalid())
	}
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM managed_backup_retention_scopes
   WHERE typeof(source_instance_id)<>'text' OR octet_length(source_instance_id) NOT BETWEEN 1 AND 128
      OR typeof(destination)<>'text' OR octet_length(destination) NOT BETWEEN 1 AND 4096 OR length(destination)>2048
      OR typeof(pending)<>'integer' OR pending NOT IN (0,1))`).Scan(&bad)
	if err != nil {
		return administrationReadError(ctx, db, err, unavailable())
	}
	if bad != 0 {
		return invalid()
	}
	return validateManagedUnusableInventory(ctx, db)
}

// Preserve observed cancellation before sanitizing a read result. A raw error
// must match this operation's context; an already recorded stop remains final.
// An independent SQL error or conclusive invalid row is not a deploy stop.
func administrationReadError(ctx context.Context, db sqlReader, err, fallback error) error {
	if stop := backupphase.RecordedStop(err); stop != backupphase.NoStop {
		return stop.With(errManagedRetentionInterrupted)
	}
	if stop := backupphase.ContextStop(ctx); stop != backupphase.NoStop {
		observed := managedTransactionReadError(ctx, db, err)
		if backupphase.RecordedStop(observed) == stop {
			return observed
		}
	}
	return fallback
}

// A failed read is not evidence that a protected keeper is corrupt.
func managedUnusableInventoryReadError(ctx context.Context, _ error) error {
	if stop := checkContext(ctx); stop != nil {
		return stop
	}
	return unavailable()
}

func validateManagedUnusableInventory(ctx context.Context, db sqlReader) error {
	// An exclusion is authorized by the exact immutable ledger identity, not
	// by a matching bundle ID alone. Treat unbound marks as invalid inventory.
	rows, err := db.QueryContext(ctx, `SELECT
 CASE WHEN typeof(u.bundle_id)='text' AND octet_length(u.bundle_id)<=128 THEN u.bundle_id END,
 CASE WHEN typeof(u.source_instance_id)='text' AND octet_length(u.source_instance_id)<=128 THEN u.source_instance_id END,
 CASE WHEN typeof(u.manifest_sha256)='text' AND octet_length(u.manifest_sha256)=64 THEN u.manifest_sha256 END,
 CASE WHEN typeof(u.recorded_at)='text' AND octet_length(u.recorded_at)<=64 THEN u.recorded_at END,
 typeof(u.destination)='text' AND octet_length(u.destination) BETWEEN 1 AND 4096 AND length(u.destination)<=2048,
 typeof(u.reason)='text' AND u.reason COLLATE BINARY IN ('missing','corrupt'),
 EXISTS(SELECT 1 FROM managed_backup_bundles b
  WHERE b.id COLLATE BINARY=u.bundle_id AND b.destination COLLATE BINARY=u.destination
    AND b.source_instance_id COLLATE BINARY=u.source_instance_id
    AND b.manifest_sha256 COLLATE BINARY=u.manifest_sha256 AND b.state COLLATE BINARY='retained')
 FROM managed_backup_unusable u`)
	if err != nil {
		return managedUnusableInventoryReadError(ctx, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, source, hash, stamp sql.NullString
		var destinationValid, reasonValid, bound bool
		if err := rows.Scan(&id, &source, &hash, &stamp, &destinationValid, &reasonValid, &bound); err != nil {
			return managedUnusableInventoryReadError(ctx, err)
		}
		at, err := time.Parse(time.RFC3339Nano, stamp.String)
		if !id.Valid || !backupID.MatchString(id.String) || !source.Valid || !instanceID.MatchString(source.String) ||
			!hash.Valid || !digest.MatchString(hash.String) || !stamp.Valid || err != nil || at.IsZero() ||
			stamp.String != managedStamp(at) || !destinationValid || !reasonValid || !bound {
			return invalid()
		}
	}
	if err := rows.Err(); err != nil {
		return managedUnusableInventoryReadError(ctx, err)
	}
	return checkContext(ctx)
}

// Validate the exact copied private bytes, without opening a mutable runtime
// store or requiring an extant SQL preflight row or repository workspace.
func validateCLIExhaustionArtifact(ctx context.Context, root string, a Artifact) error {
	attempt, limit, ok := artifactPath(a.Path)
	if !ok || limit != maxCLIExhaustionArtifactBytes || a.Bytes <= 0 || a.Bytes > limit {
		return invalid()
	}
	path := filepath.Join(root, filepath.FromSlash(a.Path))
	before, err := privateFile(path)
	if err != nil || before.Size() != a.Bytes {
		return invalid()
	}
	f, err := os.Open(path)
	if err != nil {
		return unavailable()
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return invalid()
	}
	data, err := io.ReadAll(contextReader{ctx, io.LimitReader(f, limit+1)})
	if err != nil {
		return unavailable()
	}
	after, err := privateFile(path)
	if err != nil || !os.SameFile(before, after) || int64(len(data)) != a.Bytes {
		return invalid()
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != a.SHA256 {
		return invalid()
	}
	if _, err := reviewruntime.DecodeCLIExhaustionArtifact(attempt, data); err != nil {
		return invalid()
	}
	return checkContext(ctx)
}

// Direct schema validators retain the actual reader, so the exact automatic
// rollback sentinel can be classified before the public fallback is applied.
func validatedSchemaTransactionError(ctx context.Context, db sqlReader, err error) error {
	observed := managedTransactionReadError(ctx, db, err)
	if backupphase.RecordedStop(observed) != backupphase.NoStop {
		return observed
	}
	return validatedSchemaInventoryError(ctx, err)
}

// Only a confirmed mismatch proves that the validated schema is invalid.
func validatedSchemaInventoryError(ctx context.Context, err error) error {
	if stopped := observedReadInterruption(ctx, err); stopped != nil {
		return stopped
	}
	var failure *core.Error
	if errors.As(err, &failure) && failure.Code == "schema_invalid" {
		return invalid()
	}
	return unavailable()
}

func inboxBoundaryError(ctx context.Context, err error) error {
	if inbox.IsSnapshotReadUnavailable(err) {
		return unavailable()
	}
	return snapshotReadError(ctx, nil, err, invalid())
}

// Timing annotations are optional, but a retained row must remain readable and
// replayable by the owning writer. Bound the values before returning them to
// Go; a pruned run has no remaining body against which to check its timing.
func validateHostedRequestTimes(ctx context.Context, db sqlReader) error {
	query := `SELECT CASE
		WHEN typeof(t.pull_number)='integer' AND t.pull_number>0
		 AND typeof(t.requested_at)='text' AND octet_length(t.requested_at) BETWEEN 1 AND 256
		THEN t.requested_at END`
	// A retained revision has the same original provider identity and finish
	// time after adjudication. The version PK gives a point lookup without
	// expanding one annotation by all the revisions of a run.
	query += `, r.id IS NOT NULL, CASE
			WHEN r.pull_number=t.pull_number AND r.head_sha=t.head_sha AND r.source_run_id=t.source_run_id
			 AND r.source='github-hosted-observer' AND r.channel='hosted' AND r.outcome='completed'
			 AND typeof(r.finished_at)='text' AND octet_length(r.finished_at) BETWEEN 1 AND 256
			THEN r.finished_at END,
			CASE WHEN typeof(t.project_id)='text' AND octet_length(t.project_id) BETWEEN 1 AND 256 THEN t.project_id END,
			CASE WHEN typeof(t.run_id)='text' AND octet_length(t.run_id) BETWEEN 1 AND 128 THEN t.run_id END,
			CASE WHEN typeof(t.source_run_id)='text' AND octet_length(t.source_run_id) BETWEEN 1 AND 128 THEN t.source_run_id END
			FROM review_hosted_request_times t LEFT JOIN review_run_versions r
			 ON r.project_id=t.project_id AND r.id=t.run_id AND r.version_revision=(
				SELECT v.version_revision FROM review_run_versions v
				 WHERE v.project_id=t.project_id AND v.id=t.run_id
				 ORDER BY v.version_revision DESC LIMIT 1)`
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return unavailable()
	}
	defer rows.Close()
	for rows.Next() {
		var requestedAt, finishedAt, project, runID, sourceID sql.NullString
		var hasRun bool
		if err = rows.Scan(&requestedAt, &hasRun, &finishedAt, &project, &runID, &sourceID); err != nil {
			return unavailable()
		}
		if !requestedAt.Valid {
			return invalid()
		}
		if !project.Valid || !runID.Valid || !sourceID.Valid ||
			reviews.ExternalHostedRunID(project.String, sourceID.String) != runID.String {
			return invalid()
		}
		at, err := time.Parse(time.RFC3339Nano, requestedAt.String)
		if err != nil || at.IsZero() {
			return invalid()
		}
		if hasRun {
			finish, err := time.Parse(time.RFC3339Nano, finishedAt.String)
			if !finishedAt.Valid || err != nil || !at.Before(finish) {
				return invalid()
			}
		}
	}
	if rows.Err() != nil {
		return unavailable()
	}
	return nil
}

// History verification keeps operational reads distinct from invalid captures.
func historyCollectionInventoryError(ctx context.Context, err error) error {
	if stop := checkContext(ctx); stop != nil {
		return stop
	}
	if inbox.IsSnapshotReadUnavailable(err) || errors.Is(err, sql.ErrTxDone) || errors.Is(err, driver.ErrBadConn) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return unavailable()
	}
	return invalid()
}

// A failed physical read does not establish that the snapshot is invalid.
func coordinationImportInventoryError(ctx context.Context, err error) error {
	if stop := checkContext(ctx); stop != nil {
		return stop
	}
	if errors.Is(err, inbox.ErrSnapshotReadUnavailable) {
		return unavailable()
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) && coded.Code()&255 == sqlite3.SQLITE_IOERR {
		return unavailable()
	}
	return invalid()
}

func validateQueueMembershipInventory(ctx context.Context, db sqlReader) error {
	if err := reviews.ValidateQueueMembershipSnapshot(ctx, db, false); errors.Is(err, reviews.ErrQueueMembershipInconsistent) {
		return invalid()
	} else if err != nil {
		return unavailable()
	}
	return validateExecutionQueueMembershipReferences(ctx, db)
}

// Snapshot links are checked separately. Verify only execution configuration
// references here.
func validateExecutionQueueMembershipReferences(ctx context.Context, db sqlReader) error {
	var missing bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_execution_config c
 WHERE (CASE WHEN json_valid(c.body_json) THEN json_type(c.body_json,'$.queue') END)='text'
 AND NOT EXISTS(SELECT 1 FROM review_queue_versions v WHERE v.project_id=c.project_id
 AND v.id=(CASE WHEN json_valid(c.body_json) THEN json_extract(c.body_json,'$.queue') END))
)`).Scan(&missing); err != nil {
		return classifySchemaInventoryRead(ctx, err)
	}
	if missing {
		return invalid()
	}
	return nil
}

func validateProjectHandleRows(ctx context.Context, db sqlReader) error {
	bindingsValid, err := core.ProjectHandleBindingsValid(ctx, db)
	if err != nil || !bindingsValid {
		return snapshotReadError(ctx, db, err, invalid())
	}
	addressesValid, err := core.ProjectHandleAddressesValid(ctx, db, true)
	if err != nil || !addressesValid {
		return snapshotReadError(ctx, db, err, invalid())
	}
	return checkContext(ctx)
}
