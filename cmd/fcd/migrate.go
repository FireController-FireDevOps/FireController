package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	sqlite3 "modernc.org/sqlite/lib"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// migrationSchemaState is a bounded comparison of version authority only;
// retained row data and credentials never enter the command's output.
type migrationSchemaState struct {
	version int
	stamps  map[string]string
}

func (v migrationSchemaState) same(other migrationSchemaState) bool {
	return v.version == other.version && maps.Equal(v.stamps, other.stamps)
}

// readMigrationSchemaState is used only on a checked private, regular DB file.
// The exact hot-journal recovery exception matches the existing v7 cutover.
// The caller owns any later schema transition.
func readMigrationSchemaState(ctx context.Context, dir string) (migrationSchemaState, error) {
	path := filepath.Join(dir, "firecontroller.sqlite")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return migrationSchemaState{}, nil
	}
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return migrationSchemaState{}, core.Fail("storage_unavailable", "The private database file is unavailable or unsafe.", 500)
	}
	if err = core.CheckPrivateDataDirectory(dir); err != nil {
		return migrationSchemaState{}, err
	}
	version, err := probeCutoverVersion(ctx, path, "ro")
	var coded interface{ Code() int }
	if errors.As(err, &coded) && coded.Code() == sqlite3.SQLITE_READONLY_ROLLBACK {
		version, err = probeCutoverVersion(ctx, path, "rw")
	}
	if err != nil {
		return migrationSchemaState{}, core.NormalizeStorageError(err)
	}
	if version != 0 && version != installedSchemaVersion && version != core.BaseSchemaVersion {
		return migrationSchemaState{}, core.Fail("schema_unsupported", "The database uses an unsupported FireController base schema.", 500)
	}
	if version == 0 {
		// core.Open will distinguish a pristine database from unrelated state.
		return migrationSchemaState{}, nil
	}
	db, err := openCutoverDB(path, "ro")
	if err != nil {
		return migrationSchemaState{}, core.NormalizeStorageError(err)
	}
	defer db.Close()
	var state migrationSchemaState
	if err = db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&state.version); err != nil {
		return migrationSchemaState{}, core.NormalizeStorageError(err)
	}
	if state.version != version {
		return migrationSchemaState{}, core.Fail("schema_unsupported", "The database catalog changed during migration inspection; retry with exclusive access.", 500)
	}
	if state.version == installedSchemaVersion {
		// An unsupported legacy catalog may lack metadata; the v7 cutover
		// must own that refusal, rather than the inspection inventing one.
		var hasMetadata bool
		if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='metadata')`).Scan(&hasMetadata); err != nil {
			return migrationSchemaState{}, core.NormalizeStorageError(err)
		}
		if !hasMetadata {
			return state, nil
		}
	}
	var pending bool
	if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metadata WHERE key GLOB 'backfill:*')`).Scan(&pending); err != nil {
		return migrationSchemaState{}, core.NormalizeStorageError(err)
	}
	if pending {
		return migrationSchemaState{}, core.Fail("schema_unsupported", "The database has a pending backfill this service does not know; use a compatible binary.", 500)
	}
	if state.version == installedSchemaVersion {
		// A successful v7 cutover changes base version; the converter owns
		// exact legacy stamp validation and retained-row conversion.
		return state, nil
	}
	// Like the v7 catalog reader, require bounded, exact domain stamp evidence.
	// Validate lengths before fetching text so corrupt metadata cannot inflate it.
	rows, err := db.QueryContext(ctx, `SELECT CASE WHEN length(CAST(key AS BLOB))<=256 THEN key END,
	 CASE WHEN length(CAST(value AS BLOB))<=64 THEN value END FROM metadata WHERE key LIKE 'schema:%' ORDER BY key LIMIT 129`)
	if err != nil {
		return migrationSchemaState{}, core.NormalizeStorageError(err)
	}
	defer rows.Close()
	state.stamps = make(map[string]string)
	for rows.Next() {
		var key, value sql.NullString
		if err = rows.Scan(&key, &value); err != nil {
			return migrationSchemaState{}, core.NormalizeStorageError(err)
		}
		if len(state.stamps) >= 128 || !key.Valid || !value.Valid {
			return migrationSchemaState{}, core.Fail("schema_invalid", "The stored domain schema versions exceed the migration inspection bounds.", 500)
		}
		state.stamps[key.String] = value.String
	}
	if err = rows.Err(); err != nil {
		return migrationSchemaState{}, core.NormalizeStorageError(err)
	}
	return state, nil
}

// migrationQuickCheck distinguishes an interrupted query from an integrity
// check that actually completed with a non-ok result. Keep driver diagnostics
// and database values out of the operator-facing response.
func migrationQuickCheck(ctx context.Context, db *sql.DB) (string, error) {
	var check string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&check); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", core.NormalizeStorageError(err)
	}
	if check != "ok" {
		return "", core.Fail("storage_unavailable", "The migrated database failed its integrity check.", 500)
	}
	return check, nil
}

// runMigrateCommand rehearses the daemon's existing startup schema path on a
// stopped data directory or isolated copy. It does not record a daemon boot,
// resolve provider credentials, listen, or start workers.
func runMigrateCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("fcd migrate", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // Parser errors can reflect private argument values.
	dataDir := flags.String("data-dir", "", "private stopped data directory or migration copy (required)")
	timeout := flags.Duration("timeout", 10*time.Minute, "maximum migration time (positive, at most 24h)")
	domainTimeout := flags.Duration("domain-timeout", core.DefaultSchemaMigrationTimeout, "per-domain schema deadline, as at daemon startup")
	validateSource := flags.Bool("validate-source", false, "after migration, also validate the managed-backup source inventory")
	runBackfills := flags.Bool("backfills", false, "complete registered online backfills; none are registered for this schema lineage")
	err := flags.Parse(args)
	if err == flag.ErrHelp {
		flags.SetOutput(stdout)
		flags.Usage()
		return 0
	}
	if err != nil || flags.NArg() != 0 || strings.TrimSpace(*dataDir) == "" {
		diagnostic(stderr, "configuration_invalid", "Use: fcd migrate --data-dir DIR [--timeout DURATION] [--domain-timeout DURATION] [--validate-source] [--backfills].")
		return 2
	}
	if err := core.ValidateSchemaMigrationTimeout(*timeout); err != nil {
		diagnostic(stderr, "configuration_invalid", "Use a positive --timeout of at most 24h.")
		return 2
	}
	if err := core.ValidateSchemaMigrationTimeout(*domainTimeout); err != nil {
		diagnostic(stderr, "configuration_invalid", "Use a positive --domain-timeout of at most 24h.")
		return 2
	}
	dir, err := filepath.Abs(*dataDir)
	if err != nil {
		diagnostic(stderr, "configuration_invalid", "The data directory's full path could not be found.")
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if err = ctx.Err(); err != nil {
		diagnosticError(stderr, core.NormalizeStorageError(err))
		return 3
	}
	// The restore completion marker is checked before store creation or any
	// SQLite read, and an existing directory is never adopted through a symlink.
	if err = backup.CheckDataDirectory(dir); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if _, err = os.Lstat(dir); err == nil {
		err = core.CheckPrivateDataDirectory(dir)
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	} else {
		err = core.Fail("storage_unavailable", "The private data directory is unavailable.", 500)
	}
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	before, err := readMigrationSchemaState(ctx, dir)
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	schemaStarted := time.Now()
	option := core.WithSchemaMigrationTimeout(*domainTimeout)
	if before.version == installedSchemaVersion {
		if err = upgradeInstalledV7(ctx, dir, *domainTimeout, option); err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	store, err := openGuardedDaemonStore(ctx, dir, option, reviews.WithIntegratedQueueAuthority())
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	closed := false
	defer func() {
		if !closed {
			_ = store.Close()
		}
	}()
	if err = ensureDaemonStorage(ctx, store, false, daemonStorageStartup{migrationTimeout: *domainTimeout}); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if err = backup.ValidateStartupCatalog(ctx, store); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	schemaSeconds := time.Since(schemaStarted).Seconds()
	if *runBackfills {
		if err = store.CompleteBackfills(ctx, nil, nil); err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	check, err := migrationQuickCheck(ctx, store.DB())
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	after, err := readMigrationSchemaState(ctx, dir)
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if after.version != core.BaseSchemaVersion {
		diagnostic(stderr, "schema_unsupported", "The database catalog changed during migration; retry with exclusive access.")
		return 3
	}
	result := map[string]string{"state": "migrated", "quick_check": check,
		"schema_changed": strconv.FormatBool(!before.same(after)), "schema_seconds": strconv.FormatFloat(schemaSeconds, 'f', 2, 64)}
	err = store.Close()
	closed = true
	if err != nil {
		diagnosticError(stderr, core.NormalizeStorageError(err))
		return 3
	}
	if *validateSource {
		validateStarted := time.Now()
		if err = backup.ValidateSource(ctx, dir); err != nil {
			diagnosticError(stderr, err)
			return 3
		}
		result["source_validation"] = "ok"
		result["validate_seconds"] = strconv.FormatFloat(time.Since(validateStarted).Seconds(), 'f', 2, 64)
	}
	if err = json.NewEncoder(stdout).Encode(result); err != nil {
		diagnostic(stderr, "output_failed", "The migration result could not be reported; recheck the exact data directory before retrying.")
		return 3
	}
	return 0
}
