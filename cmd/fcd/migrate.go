package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// ensureDaemonSchemas checks every storage domain and applies any pending
// schema upgrade, in startup order. The daemon and `fcd migrate` share it so a
// deploy can rehearse exactly what the new binary will run.
func ensureDaemonSchemas(ctx context.Context, store *core.Store) error {
	steps := []func(context.Context, *core.Store) error{
		jobs.EnsureSchema, projectmap.EnsureSchema, ensureTrackingTables, presentation.EnsureSchema,
		opvars.EnsureSchema, inbox.EnsureSchema, coordimport.EnsureSchema, reviews.EnsureSchema,
		publicsite.EnsureSchema, reviewexec.EnsureSchema, reviewexec.EnsureEvidenceSchema,
		reviewexec.EnsureAdjudicationSchema, reviewexec.EnsurePolicySchema,
		reviews.EnsureActiveQueueProjectionSchema, retireTerminalPullNotices, backup.EnsureManagedSchema,
		// History collection was removed; its records stay in their tables.
		func(ctx context.Context, store *core.Store) error {
			return store.EnsureSchema(ctx, "history_collection")
		},
		instancehealth.EnsureSchema,
		func(ctx context.Context, store *core.Store) error { return store.EnsureOAuthSchema(ctx) },
		func(ctx context.Context, store *core.Store) error { return store.EnsureConnectorEventsSchema(ctx) },
	}
	for _, step := range steps {
		if err := step(ctx, store); err != nil {
			return err
		}
	}
	return store.CheckBackfills(ctx, daemonBackfills())
}

// ensureTrackingTables keeps the tables of the removed milestones and tracked
// items, so any stored rows stay and backups still find the schema they expect.
func ensureTrackingTables(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, "project_tracking")
}

// retireTerminalPullNotices clears notices a closed PR left behind. It has the
// two seconds of any live write, which a cold cache on a busy disk can use up;
// the next start repeats it, so that must not stop this one (22 Dec 2026).
func retireTerminalPullNotices(ctx context.Context, store *core.Store) error {
	err := inbox.RetireTerminalPullNotices(ctx, store)
	var failure *core.Error
	if ctx.Err() == nil && errors.As(err, &failure) && failure.Code == "overloaded" {
		slog.Warn("startup notice cleanup ran out of time; the next start repeats it")
		return nil
	}
	return err
}

// daemonBackfills lists the online backfills this binary runs after it starts
// serving (docs/hosting.md#online-backfills). A schema step that leaves old
// rows without derived data records a pending marker; its backfill must be
// listed here in the same change, and startup refuses a marker it does not
// know. Remove an entry, with its readers' fallback, once it completed live.
// schemaVersions reads every recorded schema version, read-only; empty for a
// database that does not exist yet.
func schemaVersions(ctx context.Context, path string) (string, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String())
	if err != nil {
		return "", err
	}
	defer db.Close()
	var user, schema int64
	var versions sql.NullString
	if err = db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&user); err != nil {
		return "", err
	}
	// SQLite also increments schema_version for additive changes that
	// keep the same user_version and domain metadata.
	if err = db.QueryRowContext(ctx, `PRAGMA schema_version`).Scan(&schema); err != nil {
		return "", err
	}
	err = db.QueryRowContext(ctx, `SELECT group_concat(key || '=' || value, ',') FROM (SELECT key, value FROM metadata WHERE key LIKE 'schema%' ORDER BY key)`).Scan(&versions)
	return strconv.FormatInt(user, 10) + ";" + strconv.FormatInt(schema, 10) + ";" + versions.String, err
}

func daemonBackfills() []core.Backfill {
	return []core.Backfill{reviews.PullTextsBackfill()}
}

// backfillReporter writes one log line per finished or failing backfill.
func backfillReporter(stderr io.Writer) func(core.BackfillEvent) {
	return func(event core.BackfillEvent) {
		line := struct {
			Event string `json:"event"`
			core.BackfillEvent
			Failure string `json:"failure,omitempty"`
		}{Event: "backfill_" + event.State, BackfillEvent: event}
		if event.Err != nil {
			var failure *core.Error
			if errors.As(event.Err, &failure) {
				line.Failure = failure.Code
			} else {
				line.Failure = "internal"
			}
		}
		_ = json.NewEncoder(stderr).Encode(line)
	}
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

// runMigrateCommand migrates a data directory and exits without starting any
// worker, listener or provider client. Deploys run it on a copy of the
// pre-deploy snapshot before replacing the daemon.
func runMigrateCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("fcd migrate", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // Invalid arguments may contain private values.
	dataDir := flags.String("data-dir", "", "private data directory to migrate (required)")
	timeout := flags.Duration("timeout", 10*time.Minute, "maximum migration time")
	domainTimeout := flags.Duration("domain-timeout", 0, "per-domain schema deadline, as at daemon startup; defaults to --timeout")
	validateSource := flags.Bool("validate-source", false, "after migrating, run the daemon's startup backup-source validation, as a managed-backup daemon does")
	runBackfills := flags.Bool("backfills", false, "after migrating, run pending online backfills to completion (planned maintenance; the daemon otherwise runs them after it starts serving)")
	err := flags.Parse(args)
	if err == flag.ErrHelp {
		flags.SetOutput(stdout)
		flags.Usage()
		return 0
	}
	if err != nil || flags.NArg() != 0 || strings.TrimSpace(*dataDir) == "" || *timeout <= 0 || *domainTimeout < 0 {
		diagnostic(stderr, "configuration_invalid", "Use: fcd migrate --data-dir DIR [--timeout DURATION] [--domain-timeout DURATION] [--validate-source] [--backfills].")
		return 2
	}
	if *domainTimeout == 0 {
		*domainTimeout = *timeout
	}
	// A file URI cannot hold a relative path: its first folder reads as a host.
	dir, err := filepath.Abs(*dataDir)
	if err != nil {
		diagnostic(stderr, "configuration_invalid", "The data directory's full path could not be found.")
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	// A schema change runs after the daemon lock, inside a deploy's handover
	// pause; the deploy reads these timings (docs/hosting.md#zero-gap-handover).
	before, err := schemaVersions(ctx, filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		diagnostic(stderr, "storage_unavailable", "The schema versions could not be read before migrating.")
		return 3
	}
	schemaStarted := time.Now()
	store, err := openGuardedDaemonStore(ctx, dir, core.WithSchemaMigrationTimeout(*domainTimeout))
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	closed := false
	defer func() {
		if !closed {
			store.Close()
		}
	}()
	if err = ensureDaemonSchemas(ctx, store); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	schemaSeconds := time.Since(schemaStarted).Seconds()
	after, err := schemaVersions(ctx, filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		diagnostic(stderr, "storage_unavailable", "The schema versions could not be read after migrating.")
		return 3
	}
	if *runBackfills {
		if err = store.CompleteBackfills(ctx, daemonBackfills(), backfillReporter(stderr)); err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	check, err := migrationQuickCheck(ctx, store.DB())
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	result := map[string]string{"state": "migrated", "quick_check": check,
		"schema_changed": strconv.FormatBool(before != after), "schema_seconds": strconv.FormatFloat(schemaSeconds, 'f', 2, 64)}
	if *validateSource {
		// A daemon with a backup destination refuses to start unless its data
		// directory passes this validation, so a deploy checks it on its copy.
		store.Close()
		closed = true
		validateStarted := time.Now()
		if err = backup.ValidateSource(ctx, dir); err != nil {
			diagnosticError(stderr, err)
			return 3
		}
		result["source_validation"] = "ok"
		result["validate_seconds"] = strconv.FormatFloat(time.Since(validateStarted).Seconds(), 'f', 2, 64)
	}
	_ = json.NewEncoder(stdout).Encode(result)
	return 0
}
