package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"io"
	"maps"
	"math"
	sqlite3 "modernc.org/sqlite/lib"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/adoptionholds"
	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/historycollect"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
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
// Captures unchanged since base, when given, are linked from it.
func copyInventory(ctx context.Context, source, destination, id string, base *linkBase) ([]Artifact, error) {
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
				target := filepath.Join(destination, name, entry.Name())
				a, linked := base.link(relative, info, id, target)
				if !linked {
					if a, err = copyPrivate(ctx, filepath.Join(dir, entry.Name()), target, limit); err != nil {
						f.Close()
						return nil, err
					}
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
func checkBundleArtifactEntry(ctx context.Context, dir, name, child string, expected map[string]bool) (string, error) {
	if err := checkContext(ctx); err != nil {
		return "", err
	}
	relative := name + "/" + child
	if !expected[relative] {
		return "", invalid()
	}
	if _, err := privateFile(filepath.Join(dir, child)); err != nil {
		return "", err
	}
	return relative, nil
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
					relative, err := checkBundleArtifactEntry(ctx, dir, name, child.Name(), expected)
					if err != nil {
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

func validatePublicSiteIdentity(ctx context.Context, db sqlReader) error {
	var uniqueSlug bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM pragma_index_list('project_publications') i WHERE i."unique"=1 AND i.partial=0
 AND (SELECT count(*) FROM pragma_index_xinfo(i.name) WHERE key=1)=1
 AND EXISTS (SELECT 1 FROM pragma_index_xinfo(i.name) WHERE key=1 AND name='slug' AND cid>=0 AND coll='BINARY')
)`).Scan(&uniqueSlug); err != nil {
		return snapshotReadError(ctx, db, err, unavailable())
	}
	if !uniqueSlug {
		return invalid()
	}
	return nil
}

// SQLite exposes the primary-key shape through table_xinfo but not whether its
// generated rowid is AUTOINCREMENT. Verify the supported migration's leading
// declaration, rather than matching that keyword inside comments or strings.
var jobUpdateSequence = regexp.MustCompile(`(?i)^CREATE\s+TABLE\s+(?:job_updates|"job_updates")\s*\(\s*sequence\s+INTEGER\s+PRIMARY\s+KEY\s+AUTOINCREMENT\s*,`)

func validateJobUpdateIdentity(ctx context.Context, db sqlReader) error {
	var definition sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(sql AS BLOB))<=4096 THEN sql ELSE NULL END FROM sqlite_schema WHERE type='table' AND name='job_updates'`).Scan(&definition); err != nil {
		if err == sql.ErrNoRows {
			return invalid()
		}
		return snapshotReadError(ctx, db, err, unavailable())
	}
	if !definition.Valid || !jobUpdateSequence.MatchString(definition.String) {
		return invalid()
	}
	// The generated opaque ID is independently unique; an index with extra
	// columns, an expression, a partial predicate or another collation cannot
	// substitute for that identity. Index names are not part of the contract.
	var uniqueID bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM pragma_index_list('job_updates') i WHERE i."unique"=1 AND i.partial=0
 AND (SELECT count(*) FROM pragma_index_xinfo(i.name) WHERE key=1)=1
 AND EXISTS (SELECT 1 FROM pragma_index_xinfo(i.name) WHERE key=1 AND name='id' AND cid>=0 AND coll='BINARY')
)`).Scan(&uniqueID); err != nil {
		return snapshotReadError(ctx, db, err, unavailable())
	}
	if !uniqueID {
		return invalid()
	}
	return nil
}

func schemaVersionsMatch(ctx context.Context, db sqlReader) (bool, error) {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return false, snapshotReadError(ctx, db, err, unavailable())
	}
	if version <= 0 {
		return false, invalid()
	}
	_, domainsMatch, err := readDomainVersions(ctx, db)
	return version == core.SchemaVersion && domainsMatch, err
}

func readDomainVersions(ctx context.Context, db sqlReader) (map[string]int, bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT CASE WHEN length(CAST(key AS BLOB))<=128 THEN key END,CASE WHEN length(CAST(value AS BLOB))<=4096 THEN value END FROM metadata WHERE key LIKE 'schema:%' LIMIT 129`)
	if err != nil {
		return nil, false, snapshotReadError(ctx, db, err, invalid())
	}
	versions := map[string]int{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			rows.Close()
			return nil, false, snapshotReadError(ctx, db, err, invalid())
		}
		if len(versions) >= 128 || !strings.HasPrefix(key, "schema:") || key == "schema:" {
			rows.Close()
			return nil, false, invalid()
		}
		n, e := strconv.Atoi(value)
		if e != nil || n <= 0 || strconv.Itoa(n) != value {
			rows.Close()
			return nil, false, invalid()
		}
		versions[strings.TrimPrefix(key, "schema:")] = n
	}
	err = rows.Err()
	rows.Close()
	if len(versions) == 0 && err == nil {
		return nil, false, invalid()
	}
	if err != nil {
		return nil, false, snapshotReadError(ctx, db, err, invalid())
	}
	history, err := restoreHistoryPresent(ctx, db)
	if err != nil {
		return nil, false, err
	}
	want := core.BaselineDomainVersions()
	if history {
		want[core.RestoreHistoryDomain] = 1
	}
	return versions, maps.Equal(versions, want), nil
}

// ErrSnapshotSchemaOutdated identifies readable schema versions that predate
// the current baseline. The snapshot still fails ordinary validation.
var ErrSnapshotSchemaOutdated = errors.New("backup snapshot uses older schema versions")

// validateSchema accepts only the schema a new database gets: the same
// tables, indexes, views and triggers, and the same domain versions.
func validateSchema(ctx context.Context, db sqlReader, allowInactive bool) (map[string]int, error) {
	return validateBackupSchema(ctx, db, "", allowInactive)
}

// validateBackupSchema also takes the backup's ID, so that a refusal can name
// the release that wrote it. An installation has none.
func validateBackupSchema(ctx context.Context, db sqlReader, backupID string, allowInactive bool) (map[string]int, error) {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return nil, snapshotReadError(ctx, db, err, unavailable())
	}
	if version <= 0 {
		return nil, invalid()
	}
	versions, domainsMatch, err := readDomainVersions(ctx, db)
	if err != nil {
		return nil, err
	}
	if version != core.SchemaVersion || !domainsMatch {
		mismatch := releaseMismatch(ctx, db, backupID, version, versions)
		if version <= core.SchemaVersion && noNewerDomainVersions(versions) {
			return nil, errors.Join(mismatch, ErrSnapshotSchemaOutdated)
		}
		return nil, mismatch
	}
	matches, err := core.MatchesBaselineSchema(ctx, db)
	if err != nil {
		return nil, snapshotReadError(ctx, db, err, invalid())
	}
	if !matches {
		return nil, definitionMismatch(ctx, db, backupID)
	}
	// Triggers constrain new bindings, not rows written before a restore.
	// Recheck retained authority and cardinality independently. Revoked
	// credentials remain valid history, including after restore.
	var invalidBindings bool
	if err := db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM connector_credentials b JOIN credentials c ON c.id=b.credential_id WHERE c.is_admin<>0)
		OR EXISTS(SELECT 1 FROM connector_credentials GROUP BY credential_id HAVING count(DISTINCT project_id)>16)
		OR EXISTS(SELECT 1 FROM connector_credentials GROUP BY credential_id,project_id HAVING count(*)>16)
		OR EXISTS(SELECT 1 FROM connector_credentials b WHERE b.worker_id<>'*' AND NOT EXISTS(SELECT 1 FROM workers w WHERE w.project_id=b.project_id AND w.id=b.worker_id))
		OR EXISTS(SELECT 1 FROM connector_credentials b WHERE b.worker_id='*' AND EXISTS(SELECT 1 FROM connector_credentials o WHERE o.credential_id=b.credential_id AND o.project_id=b.project_id AND o.worker_id<>'*'))`).Scan(&invalidBindings); err != nil {
		return nil, snapshotReadError(ctx, db, err, invalid())
	}
	if invalidBindings {
		return nil, invalid()
	}
	if err = validatePublicSiteIdentity(ctx, db); err != nil {
		return nil, err
	}
	if err = validateJobUpdateIdentity(ctx, db); err != nil {
		return nil, err
	}
	if err = jobs.ValidateHistorySnapshot(ctx, db); err != nil {
		return nil, snapshotReadError(ctx, db, err, invalid())
	}
	if err = validateRetentionMetadata(ctx, db); err != nil {
		return nil, err
	}
	if err = validateLegacyQueuePositions(ctx, db); err != nil {
		return nil, snapshotReadError(ctx, db, err, invalid())
	}
	var empty int
	err = db.QueryRowContext(ctx, `SELECT 1 FROM receipts WHERE instance_id='' LIMIT 1`).Scan(&empty)
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, snapshotReadError(ctx, db, err, invalid())
	}
	status, err := readRecoveryStatus(ctx, db)
	if err != nil {
		return nil, snapshotReadError(ctx, db, err, invalid())
	}
	if status.State == "inactive" && !allowInactive {
		return nil, invalid()
	}
	return versions, nil
}

func noNewerDomainVersions(versions map[string]int) bool {
	want := core.BaselineDomainVersions()
	if versions[core.RestoreHistoryDomain] == 1 {
		want[core.RestoreHistoryDomain] = 1
	}
	if len(versions) != len(want) {
		return false
	}
	for domain, version := range versions {
		if version > want[domain] {
			return false
		}
	}
	return true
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
	if _, err = validateSchema(ctx, tx, false); err != nil {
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
func validateSnapshot(ctx context.Context, dataDir string, m Manifest) error {
	// The copy is not read again soon; its pages would only crowd out the live
	// database's.
	if file, err := os.Open(filepath.Join(dataDir, "firecontroller.sqlite")); err == nil {
		defer file.Close()
		defer core.DropCached(file)
	}
	return validateSnapshotContent(ctx, dataDir, m, false)
}

// unreadableReviews names the PRs whose damaged review records a checked copy
// still holds, as project/pull. A project's own records have pull 0. It names
// as many as fits accepts, then counts the rest.
func unreadableReviews(ctx context.Context, dataDir string, fits func(string) bool) (string, error) {
	db, err := openSnapshot(ctx, filepath.Join(dataDir, "firecontroller.sqlite"))
	if err != nil {
		return "", err
	}
	defer db.Close()
	_, reviews, err := reviewexec.WithReportedUnreadable(ctx, db)
	if err != nil {
		return "", snapshotReadError(ctx, db, err, invalid())
	}
	if len(reviews) == 0 {
		return "", nil
	}
	const shown = 10
	for n := min(len(reviews), shown); n > 0; n-- {
		var names []string
		for _, review := range reviews[:n] {
			names = append(names, review.ProjectID+"/"+strconv.FormatInt(review.PullNumber, 10))
		}
		if rest := len(reviews) - n; rest > 0 {
			names = append(names, "and "+strconv.Itoa(rest)+" more")
		}
		if list := strings.Join(names, ", "); fits(list) {
			return list, nil
		}
	}
	return strconv.Itoa(len(reviews)), nil
}

// allowInactive is solely for Restore's post-transaction validation after its
// own exact inactive-marker/new-identity/revocation verification.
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
	// One review record already reported as unreadable must not stop every
	// backup of the installation. The summary lists such records.
	ctx, _, err = reviewexec.WithReportedUnreadable(ctx, tx)
	if err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationSchema)
	if err := checkContext(ctx); err != nil {
		return err
	}
	versions, err := validateBackupSchema(ctx, tx, m.ID, allowInactive)
	if err != nil {
		return err
	}
	diagnostics.next(validationAdministration)
	if err := inbox.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := inbox.ValidateAttentionSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := reviews.ValidateNotificationPreferences(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := validateAdministrationContent(ctx, tx); err != nil {
		return err
	}
	if err := coordimport.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	// Published source bundles must leave room to archive their active source.
	// Live preflight/status/startup keep accepting a valid bounded history.
	if !allowInactive && versions["recovery_history"] != 0 {
		status, err := readRecoveryStatus(ctx, tx)
		var count int
		if err != nil {
			return snapshotReadError(ctx, tx, err, invalid())
		}
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM restore_history`).Scan(&count); err != nil {
			return snapshotReadError(ctx, tx, err, invalid())
		}
		if status.State == "coordination_active" && count >= maxRecoveryGenerations {
			return invalid()
		}
	}
	if err := validateSnapshotIdentity(ctx, tx, m); err != nil {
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
	for _, check := range []struct {
		since    int
		validate func(context.Context, reviews.HistoryQuery) error
	}{
		{4, reviews.ValidateHistoryReferences},
		{5, reviews.ValidateCurrentSummaries},
		{6, reviews.ValidateCurrentRunOrder},
		{15, reviews.ValidatePullTexts},
		{8, reviews.ValidateAttemptReasonsHistory},
		{13, reviews.ValidateOperationalProofHistory},
		{7, reviews.ValidatePullMetadataHistory},
	} {
		if err = check.validate(ctx, tx); err != nil {
			return retainedReviewTransactionError(ctx, tx, err)
		}
	}
	hasHostedDiscovery, err := hostedDiscoveryPresent(ctx, tx)
	if err != nil {
		return err
	}
	if hasHostedDiscovery {
		if err = reviews.ValidateExternalHostedFrontiers(ctx, tx); err != nil {
			return snapshotReadError(ctx, tx, err, invalid())
		}
	}
	diagnostics.next(validationProjectsJobs)
	if err = validateSharedProjectRows(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = jobs.ValidateProgressSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = jobs.ValidateNotesSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = projectmap.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = presentation.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = opvars.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = publicsite.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = historycollect.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = reviews.ValidateActiveQueueProjectionBackup(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = reviews.ValidateActivityIndex(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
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
	released := captureReleases{ctx: ctx, db: tx}
	if err = releasedHostedCaptures(ctx, tx); err != nil {
		return err
	}
	released.hostedTable = true
	if err = releasedCLICaptures(ctx, tx); err != nil {
		return err
	}
	released.cliTable = true
	if err = prunedHostedObservations(ctx, tx); err != nil {
		return err
	}
	if err = releasedUnreadHosted(ctx, tx); err != nil {
		return err
	}
	if err = validateEvidenceReferences(ctx, tx, refs, released); err != nil {
		return err
	}
	if err = validateCLIEvidenceRecovery(ctx, tx, dataDir, refs, released); err != nil {
		return err
	}
	if err = validateObservationReferences(ctx, tx, refs, released); err != nil {
		return err
	}
	diagnostics.next(validationExecutionControls)
	if err := reviewexec.ValidateAllowanceSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := validateHostedReplyCheckCounts(ctx, tx); err != nil {
		return err
	}
	if err := reviewexec.ValidateHostedContinuationsSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := reviewexec.ValidateSourceRetriesSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := reviewexec.ValidateOperationWaitsSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = reviewexec.ValidateSourceRefusalsSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationComparisonProofs)
	if err = reviewexec.ValidateComparisonProofs(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationApplicability)
	if err = reviewexec.ValidateReviewApplicability(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationRoutePolicy)
	if err = reviewexec.ValidateRoutePolicyFacts(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationAdoptionObligations)
	if err = adoptionholds.ValidateSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationRounds)
	if err = reviewexec.ValidateRoundSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationIntentRebindings)
	if err = reviewexec.ValidateIntentRebindingSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationDecisionHistory)
	if err = reviewexec.ValidateDecisionHistorySnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationQueueMembership)
	if err = validateQueueMembershipContent(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationNextReviews)
	if err = reviewexec.ValidateStoredNextReviews(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationSelection)
	if err = reviewexec.ValidateSelectionSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationScheduling)
	if err = reviewexec.ValidateSchedulingSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err = reviews.ValidateQueuePrioritySnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationReviewOrder)
	if err = validateReviewOrderRows(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	diagnostics.next(validationActivityEvidence)
	if err := reviewexec.ValidateActivityEvidenceSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	if err := reviewexec.ValidateHostedSubmissionEvidenceSnapshot(ctx, tx); err != nil {
		return snapshotReadError(ctx, tx, err, invalid())
	}
	return checkContext(ctx)
}

func validateSnapshotIdentity(ctx context.Context, db sqlReader, m Manifest) error {
	var identity, key string
	var sequence int64
	if err := db.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='instance_id'`).Scan(&identity); err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	if identity != m.SourceInstanceID || !instanceID.MatchString(identity) {
		return invalid()
	}
	if err := db.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='signing_key'`).Scan(&key); err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	if !digest.MatchString(key) {
		return invalid()
	}
	if err := db.QueryRowContext(ctx, `SELECT coalesce(max(sequence),0) FROM events`).Scan(&sequence); err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	if sequence != m.EventSequence {
		return invalid()
	}
	return nil
}
func hostedDiscoveryPresent(ctx context.Context, db sqlReader) (bool, error) {
	var present bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='review_hosted_discovery_state')`).Scan(&present); err != nil {
		return false, snapshotReadError(ctx, db, err, invalid())
	}
	return present, nil
}

func classifySnapshotCheck(ctx context.Context) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	return invalid()
}

func reference(refs map[string]Artifact, attempt, captureID, hash string, size int64, hosted bool) bool {
	if !attemptID.MatchString(attempt) || !digest.MatchString(hash) || captureID != "review_capture_"+hash[:32] || size <= 0 {
		return false
	}
	path := "review-captures/" + attempt + ".json"
	limit := maxCLICaptureBytes
	if hosted {
		path = "hosted-review-captures/" + attempt + "-hosted-" + hash + ".json"
		limit = maxHostedCaptureBytes
	}
	a, ok := refs[path]
	return ok && size <= limit && a.SHA256 == hash && a.Bytes == size
}

// validateCaptureReference treats signed artifact inventory as authoritative
// whenever it contains the capture. Release receipts explain only absence.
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
		if a.Bytes != size || a.SHA256 != hash {
			return invalid()
		}
		return nil
	}
	found, err := lookupRelease()
	if err != nil {
		return retainedReviewTransactionError(ctx, nil, err)
	}
	if !found {
		return invalid()
	}
	return nil
}

// Snapshot validators run on the transaction opened with ctx. Keep the
// observed error separate from a later cancellation or independent mismatch.
func snapshotReadError(ctx context.Context, db sqlReader, err, fallback error) error {
	if err == nil {
		return fallback
	}
	if observed := managedTransactionReadError(ctx, db, err); backupphase.RecordedStop(observed) != backupphase.NoStop {
		return observed
	}
	return fallback
}

type reviewStorageFailure struct{ public, cause error }

func (e *reviewStorageFailure) Error() string   { return e.public.Error() }
func (e *reviewStorageFailure) Unwrap() []error { return []error{e.public, e.cause} }

func retainedReviewTransactionError(ctx context.Context, db sqlReader, err error) error {
	if stopped := snapshotReadError(ctx, db, err, nil); stopped != nil {
		return stopped
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		switch coded.Code() & 255 {
		case sqlite3.SQLITE_FULL:
			return &reviewStorageFailure{core.Fail("backup_unavailable", "SQLite ran out of writable storage while checking retained review history.", 500), err}
		case sqlite3.SQLITE_IOERR, sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED, sqlite3.SQLITE_INTERRUPT, sqlite3.SQLITE_NOMEM, sqlite3.SQLITE_CANTOPEN:
			return unavailable()
		}
	}
	if errors.Is(err, sql.ErrTxDone) || errors.Is(err, driver.ErrBadConn) {
		return unavailable()
	}
	return invalid()
}

func validateEvidenceReferences(ctx context.Context, db sqlReader, refs map[string]Artifact, released captureReleases) error {
	rows, err := db.QueryContext(ctx, `SELECT id,project_id,attempt_id,operation_id,CASE WHEN length(CAST(body_json AS BLOB))<=2105344 THEN body_json ELSE NULL END,fingerprint FROM review_execution_evidence`)
	if err != nil {
		return retainedReviewTransactionError(ctx, db, err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		if count > maxReviewRows {
			return invalid()
		}
		if stop := checkContext(ctx); stop != nil {
			return stop
		}
		var id, project, attempt, operation, fingerprint string
		var body sql.NullString
		if err := rows.Scan(&id, &project, &attempt, &operation, &body, &fingerprint); err != nil {
			return retainedReviewTransactionError(ctx, db, err)
		}
		err := func() error {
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
			return nil
		}()
		if err = reviewexec.PassReportedOperation(ctx, db, err, operation); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return retainedReviewTransactionError(ctx, db, err)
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
WHERE NOT COALESCE(`+reviewexec.HostedCaptureReleaseValidSQL+`,0))`).Scan(&bad); err != nil {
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

// A retained counter must be an integer with room for the next recheck.
func validateHostedReplyCheckCounts(ctx context.Context, db sqlReader) error {
	var bad bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_reply_waits
WHERE typeof(checks) <> 'integer' OR checks < 0 OR checks >= ?)`, int64(math.MaxInt64)).Scan(&bad); err != nil {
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
	ctx                   context.Context
	db                    sqlReader
	hostedTable, cliTable bool
}

func (r captureReleases) hosted(attempt, hash string) (bool, error) {
	if !r.hostedTable {
		return false, nil
	}
	var found bool
	err := r.db.QueryRowContext(r.ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_capture_releases WHERE attempt_id=? AND capture_sha256=?)`, attempt, hash).Scan(&found)
	return found, err
}

func (r captureReleases) cli(attempt string) (bool, error) {
	if !r.cliTable {
		return false, nil
	}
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

func validateObservationReferences(ctx context.Context, db sqlReader, refs map[string]Artifact, released captureReleases) error {
	rows, err := db.QueryContext(ctx, `SELECT id,project_id,attempt_id,operation_id,position,capture_sha256,capture_bytes,CASE WHEN length(CAST(body_json AS BLOB))<=24576 THEN body_json ELSE NULL END FROM review_hosted_observations`)
	if err != nil {
		return retainedReviewTransactionError(ctx, db, err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		if count > maxReviewRows {
			return invalid()
		}
		if stop := checkContext(ctx); stop != nil {
			return stop
		}
		var id, project, attempt, operation, hash string
		var position, size int64
		var body sql.NullString
		if err := rows.Scan(&id, &project, &attempt, &operation, &position, &hash, &size, &body); err != nil {
			return retainedReviewTransactionError(ctx, db, err)
		}
		err := func() error {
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
			return nil
		}()
		if err = reviewexec.PassReportedOperation(ctx, db, err, operation); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return retainedReviewTransactionError(ctx, db, err)
	}
	return nil
}

// Keep administration validation queryable for cancellation and bounded-read proof.
func validateAdministrationContent(ctx context.Context, db sqlReader) error {
	if err := core.ValidateWorkerRetirementsSnapshot(ctx, db); err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	var bad int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM grants WHERE typeof(can_manage)<>'integer' OR can_manage NOT IN (0,1) OR (can_manage=1 AND (can_read<>1 OR can_write<>1))`).Scan(&bad); err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	if bad != 0 {
		return invalid()
	}
	return nil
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
		return retentionReadError(ctx, err)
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
