package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	sqlite3 "modernc.org/sqlite/lib"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

const installedSchemaVersion = 7

// This is the structural fingerprint of a fresh v7 catalog made by the
// installed writers at 606d0fa9e and 7f00cb8f. Application data is absent from the fingerprint.
const installedV7Catalog = "4bfdec4ca702358053d42f36c29885dff124f2dbe6c16f1466b3cc346f139f00"
const installedV7Stamps = "ee267eff4726c4ab8b73c03107c3c63f089f163589ad2736713eacfa6f173cd4"

type catalogObject struct {
	kind, name, table, ddl string
}

type catalogReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var errV7CutoverBudget = errors.New("installed v7 cutover budget expired")

func upgradeInstalledV7(ctx context.Context, dir string, budget time.Duration, option core.OpenOption) (resultErr error) {
	if err := core.CheckPrivateDataDirectory(dir); err != nil {
		return err
	}
	path, err := filepath.Abs(filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		return v7Invalid("The installed database path is unavailable.")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return v7Invalid("The installed database file is unavailable or unsafe.")
	}
	version, err := probeCutoverVersion(ctx, path, "ro")
	var coded interface{ Code() int }
	if errors.As(err, &coded) && coded.Code() == sqlite3.SQLITE_READONLY_ROLLBACK {
		// The private-file checks above passed. Let SQLite recover a hot
		// rollback journal through an existing-file writable connection.
		// The exclusive transition below still rechecks version and catalog.
		version, err = probeCutoverVersion(ctx, path, "rw")
	}
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	if version != installedSchemaVersion {
		return nil
	}
	parent := ctx
	ctx, cancel := context.WithTimeoutCause(parent, budget, errV7CutoverBudget)
	defer cancel()

	staging, err := os.MkdirTemp("", "firecontroller-v7-catalog-")
	if err != nil {
		return core.Fail("storage_unavailable", "The v7 transition catalog template directory could not be created.", 500)
	}
	defer os.RemoveAll(staging)
	template, err := core.Open(ctx, staging, option)
	if err != nil {
		return err
	}
	defer template.Close()
	if err = ensureDaemonStorage(ctx, template, true); err != nil {
		return err
	}

	db, err := openCutoverDB(path, "rw")
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	var nativeRollback bool
	defer func() {
		// ErrTxDone alone cannot confirm rollback; a native SQLite veto can.
		var rollbackErr error
		if !nativeRollback {
			rollbackErr = tx.Rollback()
		}
		resultErr = finishV7CutoverError(parent, ctx, resultErr, rollbackErr)
	}()
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return preserveV7CutoverStorageError(err)
	}
	if version == core.BaseSchemaVersion {
		return nil
	}
	if version != installedSchemaVersion {
		return v7Invalid("The source schema changed before the v7 transition could begin.")
	}
	source, err := readCutoverCatalog(ctx, tx)
	if err != nil {
		return preserveV7CutoverStorageError(err)
	}
	if cutoverCatalogFingerprint(source) != installedV7Catalog {
		return v7Invalid("The installed database does not match the supported v7 catalog.")
	}
	stamps, err := readCutoverStamps(ctx, tx)
	if err != nil {
		return preserveV7CutoverStorageError(err)
	}
	if cutoverStampFingerprint(stamps) != installedV7Stamps {
		return v7Invalid("The installed database does not have the supported v7 domain stamps.")
	}
	if err = validateV7OAuthDigests(ctx, tx); err != nil {
		return err
	}
	if err = validateV7HostedReservations(ctx, tx); err != nil {
		return err
	}
	if err = validateV7InboxReports(ctx, tx); err != nil {
		return err
	}
	target, err := readCutoverCatalog(ctx, template.DB())
	if err != nil {
		return preserveV7CutoverStorageError(err)
	}
	if err = applyV7Catalog(ctx, tx, template.DB(), source, target); err != nil {
		return preserveV7CutoverStorageError(err)
	}
	if err = instancehealth.BackfillInstalledV7ReportIdentity(ctx, tx); err != nil {
		return err
	}
	if err = prepareV7RetainedData(ctx, tx, template.DB()); err != nil {
		return preserveV7CutoverStorageError(err)
	}
	var violation bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)").Scan(&violation); err != nil {
		return preserveV7CutoverStorageError(err)
	}
	if violation {
		return v7Invalid("The transitioned catalog contains invalid retained relationships.")
	}
	if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", core.BaseSchemaVersion)); err != nil {
		return preserveV7CutoverStorageError(err)
	}
	if err = backup.ValidateInstalledV7Destination(ctx, tx); err != nil {
		if ctx.Err() != nil && v7CutoverBackupInterrupted(err) {
			return core.NormalizeStorageError(ctx.Err())
		}
		return err
	}
	nativeRollback, err = core.CommitSchemaTransaction(ctx, conn, tx)
	if errors.Is(err, context.DeadlineExceeded) {
		return err // Pin the SQLite deadline decision even before the timer publishes its cause.
	}
	return preserveV7CutoverStorageError(err)
}

func preserveV7CutoverStorageError(err error) error {
	if errors.Is(err, sql.ErrTxDone) {
		return err
	}
	return core.NormalizeStorageError(err)
}

func finishV7CutoverError(parent, ctx context.Context, resultErr, rollbackErr error) error {
	if !v7OwnCutoverDeadline(parent, ctx, resultErr) || !v7CutoverDeadlineError(resultErr) {
		// database/sql may win the rollback race before Commit sees cancellation.
		// Keep the child cause check above so a cutover-owned timeout still
		// reports its rollback outcome rather than a generic interruption.
		if errors.Is(resultErr, sql.ErrTxDone) {
			if err := ctx.Err(); err != nil {
				return core.NormalizeStorageError(err)
			}
			return core.NormalizeStorageError(resultErr)
		}
		if errors.Is(resultErr, context.DeadlineExceeded) {
			return core.NormalizeStorageError(resultErr)
		}
		return resultErr
	}
	message := "The installed v7 cutover exceeded its schema deadline and was rolled back. Investigate before restarting."
	if rollbackErr != nil {
		message = "The installed v7 cutover exceeded its schema deadline and rollback could not be confirmed. Investigate before restarting."
	}
	return core.Fail("schema_migration_timeout", message, 500)
}

func v7OwnCutoverDeadline(parent, ctx context.Context, err error) bool {
	// A later shutdown cannot overwrite the child's already recorded cause.
	if errors.Is(context.Cause(ctx), errV7CutoverBudget) {
		return true
	}
	if parent.Err() != nil {
		return false
	}
	// A guard may observe the absolute deadline before Go's timer signals it.
	// If the effective deadline belongs to the parent, retain that distinction.
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	pdeadline, parentHasDeadline := parent.Deadline()
	return ok && (!parentHasDeadline || deadline.Before(pdeadline)) && !time.Now().Before(deadline)
}

func v7CutoverBackupInterrupted(err error) bool {
	var failure *core.Error
	return errors.As(err, &failure) && failure.Code == "backup_unavailable"
}

func v7CutoverDeadlineError(err error) bool {
	var failure *core.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, sql.ErrTxDone) ||
		errors.As(err, &failure) && failure.Code == "overloaded"
}

func validateV7OAuthDigests(ctx context.Context, tx *sql.Tx) error {
	var conflict bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM oauth_access_tokens a JOIN credentials c ON c.token_sha256=a.token_sha256
	) OR EXISTS(
		SELECT 1 FROM (
			SELECT client_id,refresh_sha256 AS digest FROM oauth_grants
			UNION ALL
			SELECT client_id,previous_refresh_sha256 FROM oauth_grants WHERE previous_refresh_sha256<>''
		) GROUP BY client_id,digest HAVING count(*)>1
	)`).Scan(&conflict)
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	if conflict {
		return v7Invalid("The installed database contains overlapping retained OAuth credential digests.")
	}
	return nil
}

// The target serializes all Hosted reservations for an account and repository.
// Existing reservations can represent in-flight provider work. Stop before
// changing the database if the installed rows cannot all be carried forward.
func validateV7HostedReservations(ctx context.Context, tx *sql.Tx) error {
	var overlapping bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM review_execution_reservations WHERE action_class='hosted'
		GROUP BY provider,account,repository_id HAVING count(*)>1
	)`).Scan(&overlapping); err != nil {
		return core.NormalizeStorageError(err)
	}
	if overlapping {
		return v7Invalid("The installed database has overlapping Hosted execution reservations for an account and repository.")
	}
	return nil
}

// The destination writer uses the report workflow. Keep the installed columns
// but refuse a source whose question workflow would require a newer writer.
func validateV7InboxReports(ctx context.Context, tx *sql.Tx) error {
	questions, err := inbox.HasNonReportMessages(ctx, tx)
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	if questions {
		return v7Invalid("The installed database contains Inbox questions that this service cannot preserve operationally.")
	}
	return nil
}

func v7Invalid(message string) error { return core.Fail("schema_unsupported", message, 500) }

// probeCutoverVersion leaves driver errors intact so the caller can distinguish
// SQLite's exact hot-journal refusal from a generic read-only or storage error.
func probeCutoverVersion(ctx context.Context, path, mode string) (int, error) {
	db, err := openCutoverDB(path, mode)
	if err != nil {
		return 0, err
	}
	var version int
	err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
	return version, errors.Join(err, db.Close())
}

func openCutoverDB(path, mode string) (*sql.DB, error) {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{
		"mode": {mode}, "_txlock": {"exclusive"},
		"_pragma": {"foreign_keys(0)", "synchronous(FULL)", "busy_timeout(0)"},
	}.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if db != nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

func readCutoverCatalog(ctx context.Context, q catalogReader) ([]catalogObject, error) {
	rows, err := q.QueryContext(ctx, `SELECT type,name,tbl_name,CASE WHEN octet_length(sql)<=131072 THEN sql END FROM sqlite_schema
		WHERE sql IS NOT NULL AND name NOT GLOB 'sqlite_*' ORDER BY type,name LIMIT 1025`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	objects := make([]catalogObject, 0, 512)
	for rows.Next() {
		var object catalogObject
		if err = rows.Scan(&object.kind, &object.name, &object.table, &object.ddl); err != nil {
			return nil, err
		}
		if len(objects) >= 1024 {
			return nil, v7Invalid("The database catalog exceeds the supported v7 transition bounds.")
		}
		objects = append(objects, object)
	}
	return objects, rows.Err()
}

func cutoverCatalogFingerprint(objects []catalogObject) string {
	h := sha256.New()
	h.Write([]byte("FireController-v7-catalog-v1\x00"))
	for _, object := range objects {
		for _, field := range []string{object.kind, object.name, object.table, object.ddl} {
			h.Write([]byte(field))
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cutoverStampFingerprint(stamps map[string]string) string {
	keys := make([]string, 0, len(stamps))
	for key := range stamps {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte("FireController-v7-stamps-v1\x00"))
	for _, key := range keys {
		h.Write([]byte(key))
		h.Write([]byte{0})
		h.Write([]byte(stamps[key]))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
